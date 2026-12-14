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
	"mime/multipart"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// MJPEGSource represents an MJPEG stream source
type MJPEGSource struct {
	Conf    *Configuration
	factory sources.FlowFactory
	logger  *slog.Logger
	input   chan any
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
func (s *MJPEGSource) Start(factory sources.FlowFactory) error {
	return errors.New("mjpeg source has no request/reply mode: configure an 'output' or 'outputs' section")
}

// StartAsync begins processing the MJPEG stream asynchronously.
// On connection failure the source reconnects with exponential backoff.
// Set MaxRetries in Configuration to control the number of reconnect attempts
// (0 = unlimited, positive N = at most N reconnects).
func (s *MJPEGSource) StartAsync(factory sources.FlowFactory, sink streams.Sink) error {
	s.factory = factory
	s.input = make(chan any)

	// Start the downstream flow in a separate goroutine.
	go func() {
		factory.GenerateFlow(
			extension.NewChanSource(s.input),
			sink,
		)
	}()

	// ctx is cancelled on SIGTERM/SIGINT to stop the reconnect loop cleanly.
	ctx, cancel := context.WithCancel(context.Background())

	// Reconnect loop: keeps the MJPEG stream alive across transient failures.
	go func() {
		defer close(s.input)
		defer cancel()

		initialBackoff := time.Duration(s.Conf.RetryBackoffMs) * time.Millisecond
		if initialBackoff <= 0 {
			initialBackoff = time.Second
		}
		backoff := initialBackoff
		maxRetries := s.Conf.MaxRetries // 0 = unlimited
		attempt := 0

		for {
			if err := s.streamFrames(ctx, s.input); err != nil {
				if errors.Is(err, context.Canceled) {
					s.logger.Info("Stream cancelled, shutting down")
					return
				}
				// maxRetries > 0: limited; == 0: unlimited
				if maxRetries > 0 && attempt >= maxRetries {
					s.logger.Error("Max reconnect attempts exceeded, giving up",
						slog.Int("attempts", attempt),
						slog.Any("error", err))
					return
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
					return
				}
				backoff = min(backoff*2, 30*time.Second)
			} else {
				// Clean EOF — stream ended normally.
				s.logger.Info("MJPEG stream ended cleanly")
				return
			}
		}
	}()

	// Block until the process receives an interrupt or termination signal.
	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, os.Interrupt, syscall.SIGTERM)
	<-shutdown
	cancel()

	return nil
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
	// Look for "boundary=" and return the token after it
	// Handle formats like: multipart/x-mixed-replace; boundary=--myboundary
	parts := strings.Split(contentType, "boundary=")
	if len(parts) < 2 {
		return ""
	}
	b := strings.TrimSpace(parts[1])
	// Trim possible surrounding quotes
	b = strings.Trim(b, "\"'")
	// If boundary starts with two dashes, strip them for multipart.Reader
	b = strings.TrimPrefix(b, "--")
	return b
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
			event := NewMJPEGEvent(ctx, frameData, frameNum, s.Conf.URL)
			select {
			case output <- event:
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
