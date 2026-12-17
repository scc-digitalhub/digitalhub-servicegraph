// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package rtsp

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"time"

	gortsplib "github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpmjpeg"
	"github.com/pion/rtp"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/rtsp/h264"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"strings"
)

// RTSPVideoEvent carries a video frame from an RTSP stream. Its content is an
// image part (see payload.Image): the JPEG of an MJPEG stream, or the decoded
// frame of an H.264 stream. Its body is the frame as a JPEG either way; a
// decoded frame is encoded when the body is first read, so a frame that
// reaches only nodes working on its pixels is never encoded.
type RTSPVideoEvent struct {
	streams.GenericEvent
	image     *payload.Image
	frameNum  int64
	timestamp time.Time
	ctx       context.Context
	url       string
}

// NewRTSPVideoEvent creates an event for a JPEG-encoded frame.
func NewRTSPVideoEvent(ctx context.Context, jpegData []byte, frameNum int64, url string) *RTSPVideoEvent {
	return NewRTSPFrameEvent(ctx, payload.NewEncodedImage(jpegData, payload.ContentTypeJPEG), frameNum, url)
}

// NewRTSPFrameEvent creates an event for a frame, encoded or decoded.
func NewRTSPFrameEvent(ctx context.Context, frame *payload.Image, frameNum int64, url string) *RTSPVideoEvent {
	event := &RTSPVideoEvent{
		image:     frame,
		frameNum:  frameNum,
		timestamp: time.Now(),
		ctx:       ctx,
		url:       url,
	}
	event.SetMainPart(frame)
	return event
}

func (e *RTSPVideoEvent) GetContentType() string      { return "image/jpeg" }
func (e *RTSPVideoEvent) GetBody() []byte             { return streams.SerializedPart(e.image) }
func (e *RTSPVideoEvent) GetTimestamp() time.Time     { return e.timestamp }
func (e *RTSPVideoEvent) GetContext() context.Context { return e.ctx }
func (e *RTSPVideoEvent) GetURL() string              { return e.url }

func (e *RTSPVideoEvent) GetHeaders() map[string]string {
	return map[string]string{
		"Content-Type":   "image/jpeg",
		"X-Frame-Number": fmt.Sprintf("%d", e.frameNum),
		"X-Source-URL":   e.url,
	}
}

func (e *RTSPVideoEvent) GetHeader(key string) string { return e.GetHeaders()[key] }

// isDynamicMJPEG reports whether forma is MJPEG announced with a dynamic RTP
// payload type ("a=rtpmap:96 JPEG/90000") instead of the static type 26 that
// RFC 2435 assigns to it. Some servers do this (go2rtc among them); the
// library then presents the format as a generic one, although its payload is
// ordinary RTP/JPEG.
func isDynamicMJPEG(forma format.Format) bool {
	generic, ok := forma.(*format.Generic)
	return ok && strings.HasPrefix(strings.ToUpper(generic.RTPMa), "JPEG/")
}

// setupVideoTrack finds the MJPEG track in the RTSP session, registers the RTP
// callback that emits RTSPVideoEvents, and calls c.Setup on the media.
// It returns an error if no supported video format is present in the stream.
func setupVideoTrack(ctx context.Context, conf *Configuration, c *gortsplib.Client,
	desc *description.Session, output chan<- any, logger *slog.Logger) (release func(), err error) {

	var medi *description.Media
	// mjpegFmt is the format MJPEG packets are received on: *format.MJPEG, or
	// a generic format when the server announces MJPEG with a dynamic payload
	// type (see isDynamicMJPEG).
	var mjpegFmt format.Format
	var h264Fmt *format.H264

	// Initialize H.264 decoders for video formats
	for _, media := range desc.Medias {
		for _, forma := range media.Formats {
			if _, ok := forma.(*format.MJPEG); ok || isDynamicMJPEG(forma) {
				medi = media
				mjpegFmt = forma
			} else if f, ok := forma.(*format.H264); ok {
				medi = media
				h264Fmt = f
			}
		}
	}

	if medi == nil {
		return release, fmt.Errorf("no supported video format found in RTSP stream (supported: mjpeg, h264)")
	}

	if _, err := c.Setup(desc.BaseURL, medi, 0, 0); err != nil {
		return release, fmt.Errorf("setting up media track: %w", err)
	}

	var frameNum int64

	if mjpegFmt != nil {
		// The RTP payload format is that of RFC 2435 whichever payload type
		// the stream uses.
		mjpegDec := &rtpmjpeg.Decoder{}
		if err := mjpegDec.Init(); err != nil {
			return release, err
		}

		c.OnPacketRTP(medi, mjpegFmt, func(pkt *rtp.Packet) {
			jpegData, err := mjpegDec.Decode(pkt)
			if err != nil {
				if !errors.Is(err, rtpmjpeg.ErrMorePacketsNeeded) &&
					!errors.Is(err, rtpmjpeg.ErrNonStartingPacketAndNoPrevious) {
					logger.Warn("MJPEG decode error", slog.Any("error", err))
				}
				return
			}
			if len(jpegData) == 0 {
				return
			}
			frameNum++
			if (frameNum-1)%int64(conf.FrameInterval) != 0 {
				logger.Debug("Dropping MJPEG frame",
					slog.Int64("frame", frameNum),
					slog.Int("interval", conf.FrameInterval))
				return
			}
			event := NewRTSPVideoEvent(context.WithoutCancel(ctx), jpegData, frameNum, conf.URL)
			select {
			case output <- event:
			case <-ctx.Done():
			}
		})
	}
	if h264Fmt != nil {
		var h264SeenIDR bool
		h264Decoder, err := h264.NewOpenH264Decoder()
		if err != nil {
			return release, err
		}
		// The decoder is used by the packet callbacks for the whole session:
		// the caller releases it once the client has stopped (it used to be
		// closed here, before playback even started, so H.264 streams
		// produced no frames).
		release = func() { h264Decoder.Close() }
		depacketizer, err := h264Fmt.CreateDecoder()
		if err != nil {
			return release, err
		}

		// feed SPS/PPS to decoder
		initNALUs := [][]byte{}
		if len(h264Fmt.SPS) > 0 {
			initNALUs = append(initNALUs, h264Fmt.SPS)
		}
		if len(h264Fmt.PPS) > 0 {
			initNALUs = append(initNALUs, h264Fmt.PPS)
		}
		if len(initNALUs) > 0 {
			h264Decoder.Decode(initNALUs)
		}
		c.OnPacketRTP(medi, h264Fmt, func(pkt *rtp.Packet) {

			au, err := depacketizer.Decode(pkt)
			if err != nil || au == nil {
				return
			}

			// wait for first IDR frame before emitting any events
			if !h264SeenIDR {
				if !containsIDR(au) {
					return
				}
				h264SeenIDR = true
			}

			yuv, w, h, err := h264Decoder.Decode(au)
			if err != nil || yuv == nil {
				return
			}

			frameNum++
			if (frameNum-1)%int64(conf.FrameInterval) != 0 {
				logger.Debug("Dropping H.264 frame",
					slog.Int64("frame", frameNum),
					slog.Int("interval", conf.FrameInterval))
				return
			}
			// The frame is passed on decoded, without a copy: the decoder
			// returns a new buffer for every frame (the OpenH264 wrapper
			// copies the decoder's planes into it). It becomes a JPEG of
			// the configured quality only if a node or a sink reads the
			// body of the event.
			frame, err := payload.WrapI420Image(yuv, w, h, conf.JPEGQuality)
			if err != nil {
				logger.Warn("Dropping H.264 frame", slog.Int64("frame", frameNum), slog.Any("error", err))
				return
			}

			event := NewRTSPFrameEvent(context.WithoutCancel(ctx), frame, frameNum, conf.URL)
			select {
			case output <- event:
			case <-ctx.Done():
			}
		})
	}

	codec := "h264"
	if mjpegFmt != nil {
		codec = "mjpeg"
	}
	logger.Info("Video track set up", slog.String("codec", codec))
	return release, nil
}

// EncodeFrameToJPEG converts a YUV frame to JPEG format with the specified quality
func EncodeFrameToJPEG(yuv []byte, width, height int, quality int) ([]byte, error) {

	img := image.NewYCbCr(
		image.Rect(0, 0, width, height),
		image.YCbCrSubsampleRatio420,
	)

	ySize := width * height
	uvSize := ySize / 4

	copy(img.Y, yuv[:ySize])
	copy(img.Cb, yuv[ySize:ySize+uvSize])
	copy(img.Cr, yuv[ySize+uvSize:])

	// The JPEG codec of the build: the standard library's, or libjpeg-turbo.
	return payload.EncodeJPEG(img, quality)
}

// containsIDR checks whether any of the supplied NALUs is an IDR frame
func containsIDR(nalus [][]byte) bool {
	for _, n := range nalus {
		if len(n) == 0 {
			continue
		}
		if (n[0] & 0x1F) == 5 {
			return true
		}
	}
	return false
}
