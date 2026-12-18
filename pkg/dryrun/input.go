// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	httpsource "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/http"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/mjpeg"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/rtsp"
	wssource "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// Input is the one input of a dry run: a file, and how the source of the
// graph would deliver it.
//
//   - http: the file is the body of a POST request, with the content type,
//     headers and query fields given here;
//   - websocket: the file is one message, text when it is text and binary
//     otherwise;
//   - mjpeg, and rtsp with media_type video: a picture stands for a frame of
//     the camera, delivered Frames times; a video is delivered as its first
//     Frames frames, counting those the source would keep (frame_interval).
//     Reading a video needs ffmpeg;
//   - rtsp with media_type audio: an audio file is delivered as the source
//     delivers a stream, in chunks of audio_chunk_size bytes when the source
//     sets one and whole otherwise. A WAV file of integer PCM is read as it
//     is; any other audio, or the sound of a video, needs ffmpeg.
type Input struct {
	// File is the path of the input.
	File string
	// ContentType is the content type of an HTTP or WebSocket input. Empty:
	// what the content of the file shows it to be.
	ContentType string
	// Headers and Fields are the headers and the query fields of an HTTP
	// request.
	Headers map[string]string
	Fields  map[string]string
	// Frames is how many frames a camera source delivers: the times a
	// picture is repeated (1 when zero), or the frames taken from a video
	// (DefaultFrames when zero).
	Frames int
}

// DefaultFrames is how many frames of a video a dry run takes when it is not
// told.
const DefaultFrames = 10

// maxInput is the largest input file that is read into memory. A video or
// an audio file given to ffmpeg may be larger.
const maxInput = 256 << 20

// errNoFFmpeg is what reading a video or a compressed audio file ends with
// when ffmpeg is not installed.
var errNoFFmpeg = errors.New("ffmpeg is not in PATH")

// inputEvents builds the events the source of the graph would emit for the
// input, with the constructors that source uses (a frame in a dry run is the
// typed part it is in production), and says in a line what was delivered.
func inputEvents(ctx context.Context, graph *model.Graph, input Input) ([]any, string, error) {
	if input.File == "" {
		return nil, "", errors.New("a dry run needs an input: --input <file>")
	}
	info, err := os.Stat(input.File)
	if err != nil {
		return nil, "", err
	}
	if info.IsDir() {
		return nil, "", fmt.Errorf("%s is a folder", input.File)
	}
	// A file too large to read is left to ffmpeg, where a source can take
	// one.
	var data []byte
	if info.Size() <= maxInput {
		if data, err = os.ReadFile(input.File); err != nil {
			return nil, "", err
		}
	}
	tooLarge := fmt.Errorf("%s is larger than %d MB", input.File, maxInput>>20)

	source := graph.Input
	address := text(source.Spec["url"])
	name := filepath.Base(input.File)

	switch source.Kind {
	case "http":
		if data == nil {
			return nil, "", tooLarge
		}
		contentType := input.ContentType
		if contentType == "" {
			contentType = sniff(data)
		}
		query := url.Values{}
		for field, value := range input.Fields {
			query.Set(field, value)
		}
		target := "http://localhost/"
		if len(query) > 0 {
			target += "?" + query.Encode()
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(data))
		if err != nil {
			return nil, "", err
		}
		for header, value := range input.Headers {
			request.Header.Set(header, value)
		}
		request.Header.Set("Content-Type", contentType)
		event, err := httpsource.NewHTTPEventAsync(ctx, request, maxInput)
		if err != nil {
			return nil, "", err
		}
		return []any{event}, fmt.Sprintf("%s, %s, as the body of an HTTP request", name, describeBody(data, contentType)), nil

	case "websocket":
		if data == nil {
			return nil, "", tooLarge
		}
		contentType := input.ContentType
		if contentType == "" {
			contentType = sniff(data)
		}
		messageType, kind := websocket.BinaryMessage, "binary"
		if textual(contentType) && utf8.Valid(data) {
			messageType, kind = websocket.TextMessage, "text"
		}
		event, err := wssource.NewSocketEvent(ctx, data, messageType)
		if err != nil {
			return nil, "", err
		}
		return []any{event}, fmt.Sprintf("%s, %s, as a %s WebSocket message", name, describeBody(data, contentType), kind), nil

	case "mjpeg":
		frames, what, err := videoFrames(ctx, input, data, intSetting(source.Spec["frame_interval"]))
		if err != nil {
			return nil, "", err
		}
		events := make([]any, len(frames))
		for i, frame := range frames {
			events[i] = mjpeg.NewMJPEGEvent(ctx, frame, int64(i+1), address)
		}
		return events, fmt.Sprintf("%s, %s of an MJPEG stream", name, what), nil

	case "rtsp":
		if text(source.Spec["media_type"]) == "audio" {
			chunks, audio, err := audioChunks(ctx, input, data, intSetting(source.Spec["audio_chunk_size"]))
			if err != nil {
				return nil, "", err
			}
			events := make([]any, len(chunks))
			for i, chunk := range chunks {
				events[i] = rtsp.NewRTSPAudioEvent(ctx, chunk, address, "lpcm", audio.SampleRate(), audio.BitDepth(), audio.Channels())
			}
			return events, fmt.Sprintf("%s, %s, as %d chunk(s) of an RTSP audio stream", name, describePart(audio), len(chunks)), nil
		}
		frames, what, err := videoFrames(ctx, input, data, intSetting(source.Spec["frame_interval"]))
		if err != nil {
			return nil, "", err
		}
		events := make([]any, len(frames))
		for i, frame := range frames {
			events[i] = rtsp.NewRTSPVideoEvent(ctx, frame, int64(i+1), address)
		}
		return events, fmt.Sprintf("%s, %s of an RTSP video stream", name, what), nil
	}
	return nil, "", fmt.Errorf("no input can be made for a source of kind %q", source.Kind)
}

// intSetting reads a whole number from the settings of a source, where YAML
// leaves it as a number of one type or another.
func intSetting(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

// videoFrames returns the JPEG frames a camera would deliver for the input:
// a picture, as many times as asked; or the frames of a video, one out of
// interval as the source keeps them. what says which, for the report.
func videoFrames(ctx context.Context, input Input, data []byte, interval int) (frames [][]byte, what string, err error) {
	if data != nil {
		if contentType, err := payload.ImageContentType(data); err == nil {
			frame := data
			if contentType != payload.ContentTypeJPEG {
				// A camera delivers JPEG: a picture in another format is
				// encoded as one.
				decoded, err := payload.NewEncodedImage(data, contentType).Decode()
				if err != nil {
					return nil, "", fmt.Errorf("%s: %w", input.File, err)
				}
				var encoded bytes.Buffer
				if err := jpeg.Encode(&encoded, decoded, &jpeg.Options{Quality: 90}); err != nil {
					return nil, "", fmt.Errorf("%s: %w", input.File, err)
				}
				frame = encoded.Bytes()
			}
			count := max(input.Frames, 1)
			for i := 0; i < count; i++ {
				frames = append(frames, frame)
			}
			return frames, fmt.Sprintf("%s, as %d frame(s)", describeBody(frame, payload.ContentTypeJPEG), count), nil
		}
	}

	// Not a picture: a video, which ffmpeg reads.
	count := input.Frames
	if count <= 0 {
		count = DefaultFrames
	}
	dir, err := os.MkdirTemp("", "servicegraph-dryrun-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	args := []string{"-i", inputPath(input.File), "-an"}
	if interval > 1 {
		// The frames the source keeps, renumbered so that none is repeated
		// to fill the time between them.
		args = append(args, "-vf", fmt.Sprintf(`select='not(mod(n\,%d))',setpts=N/FRAME_RATE/TB`, interval))
	}
	args = append(args, "-frames:v", fmt.Sprint(count), "-q:v", "2", filepath.Join(dir, "%06d.jpg"))
	if err := ffmpeg(ctx, args...); err != nil {
		if errors.Is(err, errNoFFmpeg) {
			return nil, "", fmt.Errorf("%s is not a picture, and reading a video needs ffmpeg, which is not in PATH. Install ffmpeg, or give a picture: it stands for a frame of the camera (--frames repeats it)", input.File)
		}
		return nil, "", fmt.Errorf("%s is not a picture, and cannot be read as a video: %w", input.File, err)
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.jpg"))
	if err != nil {
		return nil, "", err
	}
	sort.Strings(names)
	for _, name := range names {
		frame, err := os.ReadFile(name)
		if err != nil {
			return nil, "", err
		}
		frames = append(frames, frame)
	}
	if len(frames) == 0 {
		return nil, "", fmt.Errorf("%s has no video frame", input.File)
	}
	what = fmt.Sprintf("a video, as its first %d frame(s) (%s)", len(frames), describeBody(frames[0], payload.ContentTypeJPEG))
	if interval > 1 {
		what = fmt.Sprintf("a video, as %d frame(s), one out of %d (%s)", len(frames), interval, describeBody(frames[0], payload.ContentTypeJPEG))
	}
	return frames, what, nil
}

// audioChunks returns the PCM of the input cut as the source delivers it: in
// chunks of chunkSize bytes when the source sets one (what is left over at
// the end, less than a chunk, is not delivered, as the source waits for a
// full one), and whole otherwise.
//
// This is how the source cuts audio when the stream is read as fast as it
// comes, not what it emits in time. The RTSP source keeps a rolling buffer
// (pkg/sources/rtsp/audio.go, startAudioFlusher): at every
// audio_processing_interval it emits the latest audio_chunk_size bytes of the
// buffer, so that its events overlap or skip audio depending on the timing,
// and without a chunk size a snapshot of the buffer, which audio_max_size
// bounds. The dry run emits consecutive chunks, or the whole file, and does
// not apply audio_max_size: a graph that passes it can still see shorter or
// overlapping audio from a live stream.
func audioChunks(ctx context.Context, input Input, data []byte, chunkSize int) ([][]byte, *payload.Audio, error) {
	var audio *payload.Audio
	if data != nil {
		if decoded, err := payload.DecodeWAV(data); err == nil && !decoded.IsFloat() {
			audio = decoded
		}
	}
	if audio == nil {
		// Not a WAV file of integer PCM: ffmpeg makes one of it.
		dir, err := os.MkdirTemp("", "servicegraph-dryrun-")
		if err != nil {
			return nil, nil, err
		}
		defer os.RemoveAll(dir)
		converted := filepath.Join(dir, "audio.wav")
		if err := ffmpeg(ctx, "-i", inputPath(input.File), "-vn", "-acodec", "pcm_s16le", converted); err != nil {
			if errors.Is(err, errNoFFmpeg) {
				return nil, nil, fmt.Errorf("%s is not a WAV file of integer PCM, and reading other audio needs ffmpeg, which is not in PATH. Install ffmpeg, or give a WAV file", input.File)
			}
			return nil, nil, fmt.Errorf("%s cannot be read as audio: %w", input.File, err)
		}
		wav, err := os.ReadFile(converted)
		if err != nil {
			return nil, nil, err
		}
		if audio, err = payload.DecodeWAV(wav); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", input.File, err)
		}
	}
	pcm, err := audio.Bytes()
	if err != nil {
		return nil, nil, err
	}
	if chunkSize <= 0 || chunkSize >= len(pcm) {
		return [][]byte{pcm}, audio, nil
	}
	var chunks [][]byte
	for start := 0; start+chunkSize <= len(pcm); start += chunkSize {
		chunks = append(chunks, pcm[start:start+chunkSize])
	}
	return chunks, audio, nil
}

// inputPath is the path of a file as ffmpeg takes it: absolute, and marked
// as a file, so that nothing in its name is read as a protocol or an option.
func inputPath(file string) string {
	if absolute, err := filepath.Abs(file); err == nil {
		file = absolute
	}
	return "file:" + file
}

// ffmpeg runs ffmpeg with the arguments, and returns what it said when it
// failed.
func ffmpeg(ctx context.Context, args ...string) error {
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		return errNoFFmpeg
	}
	command := exec.CommandContext(ctx, path, append([]string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y"}, args...)...)
	var said bytes.Buffer
	command.Stderr = &said
	if err := command.Run(); err != nil {
		message := strings.Join(strings.Fields(said.String()), " ")
		if len(message) > 300 {
			message = message[:300] + "..."
		}
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("ffmpeg: %s", message)
	}
	return nil
}

// textual says whether a content type is that of text.
func textual(contentType string) bool {
	mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	return mediaType == "" || strings.HasPrefix(mediaType, "text/") || mediaType == "application/json" ||
		strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "/xml") || strings.HasSuffix(mediaType, "+xml")
}
