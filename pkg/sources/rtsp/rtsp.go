// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package rtsp provides an RTSP source that connects to an RTSP server and
// emits events into the service-graph processing pipeline.
//
// Set media_type to "video" to receive frames as RTSPVideoEvents: MJPEG, or
// H.264 when the binary is built with the openh264 tag.
// Set media_type to "audio" to receive rolling LPCM snapshots as RTSPAudioEvents.
// The codec is auto-detected from the stream; an error is returned when no
// supported format is found.
package rtsp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync/atomic"
	"time"

	gortsplib "github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// RTSPSource connects to an RTSP server and feeds video or audio events into the
// service-graph processing pipeline.
type RTSPSource struct {
	Conf    *Configuration
	factory sources.FlowFactory
	logger  *slog.Logger
	input   chan any
	playing atomic.Bool
}

// NewRTSPSource creates a new RTSPSource from the supplied Configuration.
func NewRTSPSource(conf *Configuration) *RTSPSource {
	s := &RTSPSource{Conf: conf}
	s.logger = slog.Default().With(
		slog.Group("source",
			slog.String("name", "rtsp"),
			slog.String("type", "source"),
		),
	)
	return s
}

// Start is not supported: an RTSP stream has no caller to reply to, so the
// source needs an output sink (see StartAsync). Graph validation rejects such
// configurations before this is reached.
func (s *RTSPSource) Start(ctx context.Context, factory sources.FlowFactory) error {
	return errors.New("rtsp source has no request/reply mode: configure an 'output' or 'outputs' section")
}

// StartAsync reads the RTSP stream and feeds its events to the flow until ctx
// is cancelled, the stream ends, or reconnecting is given up.
//
// It reconnects automatically on transient failures using exponential
// back-off. MaxRetries bounds the number of consecutive reconnect attempts
// (0 = unlimited); when it is exceeded StartAsync returns an error, so the
// application stops instead of idling without a stream.
//
// In every case the flow's input is then closed and the events already
// accepted are given the drain timeout to reach the sink.
func (s *RTSPSource) StartAsync(ctx context.Context, factory sources.FlowFactory, sink streams.Sink) error {
	s.factory = factory
	input := make(chan any)
	s.input = input

	// The flow is built first: a failure is returned instead of surfacing
	// when the first event arrives.
	flowDone, err := factory.GenerateFlow(ctx, extension.NewChanSource(input), sink)
	if err != nil {
		return fmt.Errorf("rtsp source: %w", err)
	}

	runErr := s.run(ctx, input)

	// Every session has ended (streamMedia waits for its producers): the
	// input can be closed.
	close(input)
	sources.WaitDrained(flowDone, sources.DrainRemaining(ctx), s.logger)
	return runErr
}

// run keeps the RTSP session alive across transient failures. It returns nil
// when ctx is cancelled or the stream ends cleanly, and an error when the
// reconnect attempts are exhausted.
func (s *RTSPSource) run(ctx context.Context, output chan any) error {
	initialBackoff := time.Duration(s.Conf.RetryBackoff) * time.Millisecond
	if initialBackoff <= 0 {
		initialBackoff = time.Second
	}
	backoff := initialBackoff
	maxRetries := s.Conf.MaxRetries
	attempt := 0

	for {
		delivered, err := s.session(ctx, output)
		if ctx.Err() != nil {
			s.logger.Info("Stopping: RTSP session closed")
			return nil
		}
		if err == nil {
			s.logger.Info("RTSP stream ended cleanly")
			return nil
		}
		// A session that delivered events was a working connection: a later
		// failure starts a new series of attempts. How long the session
		// lasted says nothing - a server that accepts the connection and
		// then sends nothing keeps every attempt open until it times out.
		if delivered > 0 {
			attempt = 0
			backoff = initialBackoff
		}
		if maxRetries > 0 && attempt >= maxRetries {
			s.logger.Error("Max RTSP reconnect attempts exceeded",
				slog.Int("attempts", attempt),
				slog.Any("error", err))
			return fmt.Errorf("rtsp source: giving up after %d reconnect attempts: %w", attempt, err)
		}
		attempt++
		s.logger.Warn("RTSP stream error, reconnecting",
			slog.Any("error", err),
			slog.Int("attempt", attempt),
			slog.Duration("backoff", backoff))
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return nil
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// Ready implements sources.ReadinessReporter: the source is ready while an
// RTSP session is playing.
func (s *RTSPSource) Ready() bool {
	return s.playing.Load()
}

// session runs one RTSP session (see streamMedia) and returns how many events
// it delivered to output.
func (s *RTSPSource) session(ctx context.Context, output chan any) (delivered int64, err error) {
	// The session's producers write to their own channel; a forwarder passes
	// the events on and counts them.
	sessionOut := make(chan any)
	forwarded := make(chan struct{})
	go func() {
		defer close(forwarded)
		for event := range sessionOut {
			select {
			case output <- event:
				delivered++
			case <-ctx.Done():
			}
		}
	}()
	err = s.streamMedia(ctx, sessionOut)
	// streamMedia has stopped every producer before returning.
	close(sessionOut)
	<-forwarded
	return delivered, err
}

// streamMedia establishes an RTSP session, sets up the configured track, and
// streams data until the context is cancelled or the server closes the session.
//
// When it returns nothing writes to output any more: the session's context is
// cancelled, the client is closed (which waits for its packet callbacks) and
// the audio flusher has exited.
func (s *RTSPSource) streamMedia(ctx context.Context, output chan any) error {
	s.logger.Info("Connecting to RTSP stream", slog.String("url", s.Conf.URL))

	u, err := base.ParseURL(s.Conf.URL)
	if err != nil {
		return fmt.Errorf("parsing RTSP URL: %w", err)
	}

	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host}
	if err := c.Start(); err != nil {
		return fmt.Errorf("starting RTSP client: %w", err)
	}
	// releaseTrack frees what the track's packet callbacks use (the H.264
	// decoder). It runs after Close, which stops the callbacks.
	var releaseTrack func()
	defer func() {
		c.Close()
		if releaseTrack != nil {
			releaseTrack()
		}
	}()
	// The session context ends with this session, not with the source: it
	// releases the producers of this session only. (Deferred after Close, so
	// it is cancelled first and callbacks blocked on a send let go.)
	sessCtx, endSession := context.WithCancel(ctx)
	defer endSession()
	// Describe, Setup and Play do not take a context: closing the client is
	// what makes them return when the source is stopped while it is still
	// connecting (to a server that does not answer, they would wait for the
	// client's read timeout).
	stopWatching := context.AfterFunc(ctx, c.Close)
	defer stopWatching()

	desc, _, err := c.Describe(u)
	if err != nil {
		return fmt.Errorf("describing RTSP stream: %w", err)
	}

	switch s.Conf.MediaType {
	case MediaTypeVideo:
		release, err := setupVideoTrack(sessCtx, s.Conf, c, desc, output, s.logger)
		releaseTrack = release
		if err != nil {
			return err
		}
		if _, err := c.Play(nil); err != nil {
			return fmt.Errorf("starting RTSP play: %w", err)
		}
		s.logger.Info("RTSP video play started")
		s.playing.Store(true)
		defer s.playing.Store(false)
		return s.waitForEnd(ctx, c)
	case MediaTypeAudio:
		buf := newAudioBuffer(s.Conf.AudioMaxSize)
		audioFmt, err := setupAudioTrack(s.Conf, c, desc, buf, s.logger)
		if err != nil {
			return err
		}
		if _, err := c.Play(nil); err != nil {
			return fmt.Errorf("starting RTSP play: %w", err)
		}
		s.logger.Info("RTSP audio play started")
		s.playing.Store(true)
		defer s.playing.Store(false)
		flusherDone := startAudioFlusher(sessCtx, s.Conf, buf, audioFmt, output)
		err = s.waitForEnd(ctx, c)
		endSession()
		<-flusherDone
		return err
	default:
		return fmt.Errorf("unknown media_type %q", s.Conf.MediaType)
	}
}

// waitForEnd blocks until ctx is cancelled or c.Wait() returns.
func (s *RTSPSource) waitForEnd(ctx context.Context, c *gortsplib.Client) error {
	waitErr := make(chan error, 1)
	go func() { waitErr <- c.Wait() }()
	select {
	case err := <-waitErr:
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	case <-ctx.Done():
		return nil
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Registration
// ─────────────────────────────────────────────────────────────────────────────

func init() {
	sources.RegistrySingleton.Register("rtsp", &RTSPSourceProcessor{})
}

// RTSPSourceProcessor implements sources.Converter and sources.Validator.
type RTSPSourceProcessor struct {
	sources.Converter
	sources.Validator
}

// RequiresOutput implements sources.OutputRequirer: the RTSP source has no
// request/reply mode.
func (p *RTSPSourceProcessor) RequiresOutput() bool { return true }

// Convert constructs an RTSPSource from the provided InputSpec.
func (p *RTSPSourceProcessor) Convert(input model.InputSpec) (sources.Source, error) {
	conf, err := parseConfiguration(input.Spec)
	if err != nil {
		return nil, err
	}
	return NewRTSPSource(conf), nil
}

// Validate checks that the Configuration is coherent.
func (p *RTSPSourceProcessor) Validate(input model.InputSpec) error {
	_, err := parseConfiguration(input.Spec)
	return err
}

// parseConfiguration is the single entry point turning a source spec into a
// Configuration: decode (strict), validate, apply defaults. Both Validate and
// Convert use it so they always agree.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	// retry_backoff is the older name of retry_backoff_ms.
	if old, set := spec["retry_backoff"]; set {
		if _, both := spec["retry_backoff_ms"]; both {
			return nil, fmt.Errorf("rtsp source: set retry_backoff_ms only: retry_backoff is its older name")
		}
		renamed := maps.Clone(spec)
		delete(renamed, "retry_backoff")
		renamed["retry_backoff_ms"] = old
		spec = renamed
	}
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.URL == "" {
		return nil, fmt.Errorf("rtsp source: 'url' is required")
	}
	if conf.MediaType != MediaTypeVideo && conf.MediaType != MediaTypeAudio {
		return nil, fmt.Errorf("rtsp source: 'media_type' must be %q or %q, got %q",
			MediaTypeVideo, MediaTypeAudio, conf.MediaType)
	}
	if conf.FrameInterval < 0 {
		return nil, fmt.Errorf("rtsp source: frame_interval must be >= 0")
	}
	if conf.JPEGQuality < 0 || conf.JPEGQuality > 100 {
		return nil, fmt.Errorf("rtsp source: jpeg_quality must be between 1 and 100")
	}
	if conf.AudioMaxSize < 0 {
		return nil, fmt.Errorf("rtsp source: audio_max_size must be >= 0")
	}
	if conf.AudioProcessingInterval < 0 {
		return nil, fmt.Errorf("rtsp source: audio_processing_interval must be >= 0")
	}
	if conf.AudioChunkSize < 0 {
		return nil, fmt.Errorf("rtsp source: audio_chunk_size must be >= 0")
	}
	if conf.MaxRetries < 0 {
		return nil, fmt.Errorf("rtsp source: max_retries must be >= 0")
	}
	if conf.RetryBackoff < 0 {
		return nil, fmt.Errorf("rtsp source: retry_backoff_ms must be >= 0")
	}
	parsed := NewConfiguration(
		conf.URL,
		conf.MediaType,
		WithFrameInterval(conf.FrameInterval),
		WithJPEGQuality(conf.JPEGQuality),
		WithAudioMaxSize(conf.AudioMaxSize),
		WithAudioProcessingInterval(conf.AudioProcessingInterval),
		WithAudioChunkSize(conf.AudioChunkSize),
		WithMaxRetries(conf.MaxRetries),
		WithRetryBackoff(conf.RetryBackoff),
	)
	// A chunk larger than the buffer could never be filled: the source would
	// connect and never emit anything.
	if parsed.AudioChunkSize > parsed.AudioMaxSize {
		return nil, fmt.Errorf("rtsp source: audio_chunk_size (%d) must not exceed audio_max_size (%d)",
			parsed.AudioChunkSize, parsed.AudioMaxSize)
	}
	return parsed, nil
}
