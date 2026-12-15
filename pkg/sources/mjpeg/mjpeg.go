// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package mjpeg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// MJPEGSource represents an MJPEG stream source
type MJPEGSource struct {
	Conf      *Configuration
	factory   sources.FlowFactory
	logger    *slog.Logger
	input     chan any
	connected atomic.Bool
	// sessionFrames counts the frames delivered by the current connection.
	sessionFrames atomic.Int64
}

// NewMJPEGSource creates a new MJPEG source with the given configuration
func NewMJPEGSource(conf *Configuration) *MJPEGSource {
	source := &MJPEGSource{}
	source.Conf = conf
	source.logger = slog.Default()
	source.logger = source.logger.With(slog.Group("source",
		slog.String("name", "mjpeg"),
		slog.String("type", "source")))

	return source
}

// Start is not supported: an MJPEG stream has no caller to reply to, so the
// source needs an output sink (see StartAsync). Graph validation rejects such
// configurations before this is reached.
func (s *MJPEGSource) Start(ctx context.Context, factory sources.FlowFactory) error {
	return errors.New("mjpeg source has no request/reply mode: configure an 'output' or 'outputs' section")
}

// StartAsync reads the MJPEG stream and feeds its frames to the flow until
// ctx is cancelled, the stream ends, or reconnecting is given up.
//
// On connection failure the source reconnects with exponential backoff.
// MaxRetries bounds the number of consecutive reconnect attempts (0 =
// unlimited); when it is exceeded StartAsync returns an error, so the
// application stops instead of idling without a stream.
//
// In every case the flow's input is then closed and the frames already
// accepted are given the drain timeout to reach the sink.
func (s *MJPEGSource) StartAsync(ctx context.Context, factory sources.FlowFactory, sink streams.Sink) error {
	s.factory = factory
	input := make(chan any)
	s.input = input

	// The flow is built first: a failure is returned instead of surfacing
	// when the first frame arrives.
	flowDone, err := factory.GenerateFlow(ctx, extension.NewChanSource(input), sink)
	if err != nil {
		return fmt.Errorf("mjpeg source: %w", err)
	}

	runErr := s.run(ctx, input)

	// run is the only producer and has returned: the input can be closed.
	close(input)
	sources.WaitDrained(flowDone, sources.DrainRemaining(ctx), s.logger)
	return runErr
}

// run keeps the MJPEG stream alive across transient failures. It returns nil
// when ctx is cancelled or the stream ends cleanly, and an error when the
// reconnect attempts are exhausted.
func (s *MJPEGSource) run(ctx context.Context, output chan any) error {
	initialBackoff := time.Duration(s.Conf.RetryBackoffMs) * time.Millisecond
	if initialBackoff <= 0 {
		initialBackoff = time.Second
	}
	backoff := initialBackoff
	maxRetries := s.Conf.MaxRetries // 0 = unlimited
	attempt := 0

	for {
		s.sessionFrames.Store(0)
		err := s.streamFrames(ctx, output)
		if ctx.Err() != nil {
			s.logger.Info("Stopping: stream closed")
			return nil
		}
		if err == nil {
			// Clean EOF — stream ended normally.
			s.logger.Info("MJPEG stream ended cleanly")
			return nil
		}
		// A session that delivered frames was a working connection: a later
		// failure starts a new series of attempts. How long the session
		// lasted says nothing - a camera that accepts the connection and
		// then sends nothing keeps every attempt open for read_timeout.
		if s.sessionFrames.Load() > 0 {
			attempt = 0
			backoff = initialBackoff
		}
		// maxRetries > 0: limited; == 0: unlimited
		if maxRetries > 0 && attempt >= maxRetries {
			s.logger.Error("Max reconnect attempts exceeded, giving up",
				slog.Int("attempts", attempt),
				slog.Any("error", err))
			return fmt.Errorf("mjpeg source: giving up after %d reconnect attempts: %w", attempt, err)
		}
		attempt++
		s.logger.Warn("MJPEG stream error, reconnecting",
			slog.Any("error", err),
			slog.Int("attempt", attempt),
			slog.Duration("backoff", backoff),
		)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return nil
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// Ready implements sources.ReadinessReporter: the source is ready while it is
// connected to its stream.
func (s *MJPEGSource) Ready() bool {
	return s.connected.Load()
}

// streamFrames connects to the MJPEG stream and processes frames
func (s *MJPEGSource) streamFrames(ctx context.Context, output chan any) error {
	s.logger.Info("Connecting to MJPEG stream", slog.String("url", s.Conf.URL))

	// The stream is open-ended, so a whole-request timeout cannot be used.
	// Instead a watchdog cancels the request when no frame arrives within
	// ReadTimeout; it covers connecting as well as a stalled stream.
	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()
	wd := newReadWatchdog(time.Duration(s.Conf.ReadTimeout)*time.Second, cancelReq)
	defer wd.stop()

	client := &http.Client{}

	// Create request
	req, err := http.NewRequestWithContext(reqCtx, "GET", s.Conf.URL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// Send request
	resp, err := client.Do(req)
	if err != nil {
		if wd.expired() {
			return fmt.Errorf("failed to connect to MJPEG stream: %w", errReadTimeout)
		}
		return fmt.Errorf("failed to connect to MJPEG stream: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	// Read the boundary from Content-Type header
	contentType := resp.Header.Get("Content-Type")
	boundary := s.extractBoundary(contentType)
	if boundary == "" {
		s.logger.Warn("Could not extract boundary from Content-Type, using default")
		boundary = "--myboundary"
	} else {
		boundary = "--" + boundary
	}

	s.connected.Store(true)
	defer s.connected.Store(false)
	s.logger.Info("Connected to MJPEG stream",
		slog.String("content-type", contentType),
		slog.String("boundary", boundary))

	// Process multipart stream
	err = s.processMultipartStream(ctx, resp.Body, boundary, output, wd)
	if err != nil && wd.expired() && ctx.Err() == nil {
		// The watchdog cancelled the request: report a timeout (which is
		// retried) rather than a cancellation (which means shutdown).
		return fmt.Errorf("no frame received within %ds: %w", s.Conf.ReadTimeout, errReadTimeout)
	}
	return err
}

// errReadTimeout reports that the stream produced no data within ReadTimeout.
var errReadTimeout = errors.New("mjpeg read timeout")

// readWatchdog calls cancel when reset has not been called for timeout.
type readWatchdog struct {
	timeout time.Duration
	timer   *time.Timer
	fired   atomic.Bool
}

func newReadWatchdog(timeout time.Duration, cancel context.CancelFunc) *readWatchdog {
	wd := &readWatchdog{timeout: timeout}
	if timeout > 0 {
		wd.timer = time.AfterFunc(timeout, func() {
			wd.fired.Store(true)
			cancel()
		})
	}
	return wd
}

func (wd *readWatchdog) reset() {
	if wd != nil && wd.timer != nil {
		wd.timer.Reset(wd.timeout)
	}
}

func (wd *readWatchdog) stop() {
	if wd != nil && wd.timer != nil {
		wd.timer.Stop()
	}
}

func (wd *readWatchdog) expired() bool {
	return wd != nil && wd.fired.Load()
}

func (s *MJPEGSource) extractBoundary(contentType string) string {
	return extractBoundary(contentType)
}

// extractBoundary returns the multipart boundary of a Content-Type such as
// `multipart/x-mixed-replace; boundary=frame; charset=utf-8`, without the
// leading "--" some cameras include in it, or "" if there is none.
func extractBoundary(contentType string) string {
	var b string
	if _, params, err := mime.ParseMediaType(contentType); err == nil {
		b = params["boundary"]
	} else {
		// Some cameras send values mime rejects (an unquoted boundary with
		// characters that need quoting): read the parameter by hand,
		// stopping at the next parameter.
		for _, part := range strings.Split(contentType, ";") {
			name, value, found := strings.Cut(strings.TrimSpace(part), "=")
			if found && strings.EqualFold(strings.TrimSpace(name), "boundary") {
				b = strings.Trim(strings.TrimSpace(value), "\"'")
				break
			}
		}
	}
	// multipart.Reader expects the boundary without the leading dashes.
	return strings.TrimPrefix(b, "--")
}

// processMultipartStream reads and processes the multipart MJPEG stream
func (s *MJPEGSource) processMultipartStream(ctx context.Context, body io.Reader, boundary string, output chan any, wd *readWatchdog) error {
	// multipart.NewReader expects the boundary without the leading "--"
	boundary = strings.TrimPrefix(boundary, "--")
	mr := multipart.NewReader(body, boundary)
	frameNum := int64(0)

	for {
		select {
		case <-ctx.Done():
			s.logger.Info("Context cancelled, stopping stream")
			return ctx.Err()
		default:
		}

		part, err := mr.NextPart()
		if err == io.EOF {
			// End of stream
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to read next part: %w", err)
		}

		// Read full part content
		frameData, err := io.ReadAll(part)
		if err != nil {
			return fmt.Errorf("failed to read part data: %w", err)
		}

		frameNum++
		// A frame arrived: the stream is alive. The watchdog is paused while
		// the frame is handed to the (possibly slow) pipeline below, so
		// back-pressure is not mistaken for a stalled camera.
		wd.stop()

		// Apply processing factor: process frames where (frameNum-1) % FrameInterval == 0
		if (frameNum-1)%int64(s.Conf.FrameInterval) == 0 {
			// The event outlives the stream context: a frame that entered the
			// flow is processed to the end even when the source is stopping.
			event := NewMJPEGEvent(context.WithoutCancel(ctx), frameData, frameNum, s.Conf.URL)
			select {
			case output <- event:
				s.sessionFrames.Add(1)
			case <-ctx.Done():
				return ctx.Err()
			}
		} else {
			s.logger.Debug("Skipping frame",
				slog.Int64("frame", frameNum),
				slog.Int("factor", s.Conf.FrameInterval))
		}
		wd.reset()
	}
}

// init registers the MJPEG source in the sources registry
func init() {
	sources.RegistrySingleton.Register("mjpeg", &MJPEGSourceProcessor{})
}

// MJPEGSourceProcessor implements the Converter and Validator interfaces
type MJPEGSourceProcessor struct {
	sources.Converter
	sources.Validator
}

// RequiresOutput implements sources.OutputRequirer: the MJPEG source has no
// request/reply mode.
func (c *MJPEGSourceProcessor) RequiresOutput() bool { return true }

// Convert converts a model.InputSpec to an MJPEG source
func (c *MJPEGSourceProcessor) Convert(input model.InputSpec) (sources.Source, error) {
	conf, err := parseConfiguration(input.Spec)
	if err != nil {
		return nil, err
	}
	return NewMJPEGSource(conf), nil
}

// Validate validates the MJPEG source configuration
func (c *MJPEGSourceProcessor) Validate(input model.InputSpec) error {
	_, err := parseConfiguration(input.Spec)
	return err
}

// parseConfiguration is the single entry point turning a source spec into a
// Configuration: decode (strict), validate, apply defaults. Both Validate and
// Convert use it so they always agree.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.URL == "" {
		return nil, fmt.Errorf("URL is required")
	}
	if conf.FrameInterval < 0 {
		return nil, fmt.Errorf("frame interval must be at least 1")
	}
	if _, set := spec["frame_interval"]; set && conf.FrameInterval < 1 {
		return nil, fmt.Errorf("frame interval must be at least 1")
	}
	if conf.ReadTimeout < 0 {
		return nil, fmt.Errorf("read timeout must be non-negative")
	}
	if conf.MaxRetries < 0 {
		return nil, fmt.Errorf("max retries must be non-negative")
	}
	if conf.RetryBackoffMs < 0 {
		return nil, fmt.Errorf("retry backoff must be non-negative")
	}
	withDefaults := NewConfiguration(conf.URL, conf.FrameInterval, conf.ReadTimeout)
	withDefaults.MaxRetries = conf.MaxRetries
	withDefaults.RetryBackoffMs = conf.RetryBackoffMs
	return withDefaults, nil
}
