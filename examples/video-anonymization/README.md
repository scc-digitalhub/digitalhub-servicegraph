<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Video Anonymization Pipeline Example

This example demonstrates a real-time video anonymization pipeline using the **digitalhub-servicegraph** framework. The pipeline processes MJPEG video streams and automatically detects and anonymizes faces using advanced computer vision techniques.

## Overview

The Video Anonymization pipeline consists of:

1. **MJPEG Source**: Captures frames from a video stream (webcam, IP camera, or video file)
2. **HTTP Client Node**: Sends frames to the anonymization service
3. **Anonymization Service**: Detects and blurs/pixelates faces using OpenCV
4. **MJPEG Sink**: Serves the anonymized frames as a live MJPEG stream at http://localhost:7777/stream

### Features

- **Real-time face detection** using DNN-based or Haar Cascade detectors
- **Multiple anonymization methods**: Gaussian blur or pixelation
- **Configurable processing**: Adjustable blur intensity, pixel size, and frame rate
- **Privacy-focused**: Processes video streams locally without cloud dependencies
- **Production-ready**: Docker support for easy deployment
- **Extensible**: Easy to add detection for other objects (e.g., license plates)

## Architecture

```
┌──────────────┐     ┌──────────────┐     ┌────────────────────┐     ┌──────────┐
│ MJPEG Source │────>│ HTTP Client  │────>│ Anonymization      │────>│  MJPEG   │
│ (Video       │     │ Node         │     │ Service            │     │  Sink    │
│  Stream)     │     │              │     │ (Face Detection)   │     │          │
└──────────────┘     └──────────────┘     └────────────────────┘     └──────────┘
                                                    │
                                                    v
                                          ┌──────────────────┐
                                          │ OpenCV DNN       │
                                          │ Face Detector    │
                                          └──────────────────┘
```

## Face Detection Technology

The service supports two face detection methods:

### DNN-based Face Detector (Recommended)
- **Model**: ResNet-10 SSD face detector
- **Accuracy**: Higher detection rate, works better with varied angles and lighting
- **Performance**: Slightly slower but more reliable
- **Auto-downloaded**: Models are fetched automatically during setup

### Haar Cascade Detector (Fallback)
- **Model**: OpenCV built-in Haar Cascade classifier
- **Accuracy**: Good for frontal faces in good lighting
- **Performance**: Faster processing
- **No downloads**: Comes pre-installed with OpenCV

The service automatically uses DNN detector if models are available, otherwise falls back to Haar Cascade.

## Quick Start

### Prerequisites

- Docker (or Podman) with Compose
- Go 1.26 or later, to build Service Graph
- Python 3.8 or later, only to run the anonymization service outside Docker (options 2 and 3)

The pipeline reads the MJPEG stream `example` from a [go2rtc](https://github.com/AlexxIT/go2rtc) server at `localhost:1984`. The Compose file starts go2rtc, which serves the sample video [`config/video.mp4`](config/video.mp4) (a 15-second street scene); see [MJPEG Stream Sources](#mjpeg-stream-sources) to use a camera instead.

Build Service Graph once, from the repository root:

```bash
go build -o servicegraph .
```

### Running the Pipeline

#### Option 1: Docker Compose (recommended)

1. Start the video source and the anonymization service:

```bash
cd examples/video-anonymization
docker compose up --build -d
curl http://localhost:8000/health
# {"detector":"haar","status":"healthy"}
```

2. Run the pipeline:

```bash
../../servicegraph anonymization-pipeline.yaml
```

3. Open http://localhost:7777/stream in a browser.

#### Blurring in the graph

`anonymization-pipeline-media.yaml` moves the blurring from the service into the graph. The service is only asked where the faces are (`POST /faces`); a [media node](../../README.md#media-node) blurs them in the frame the source produced, which travels through the graph as a [named part](../../README.md#images-audio-and-tensors):

```bash
../../servicegraph anonymization-pipeline-media.yaml
```

The stream at http://localhost:7777/stream looks the same. The frame is no longer sent back by the service, and the blurring can be changed in the pipeline file (`blur` to `pixelate`, another `kernel`) without touching the service. On a frame of the sample video the result differs from the service's own by less than half a level out of 255 per pixel value on average, at the same JPEG quality. The pipeline encodes its frames at quality 80, the service at 95: add `- encode: {quality: 95}` after the `blur` operation to match it.

#### Option 2: Anonymization service with Make

1. Set up and start the service locally (it uses the DNN face detector if `make setup` downloaded its models):

```bash
cd examples/video-anonymization
make setup
make start
```

2. In a separate terminal, start only the video source, then the pipeline:

```bash
cd examples/video-anonymization
docker compose up -d go2rtc
../../servicegraph anonymization-pipeline.yaml
```

#### Option 3: Manual Execution

1. Start the anonymization service:

```bash
source venv/bin/activate
python3 anonymization_service.py
```

2. In a separate terminal, start the video source and run the pipeline as in option 2.

### What to Expect

Service Graph connects to the stream and starts the MJPEG server:

```
level=INFO msg="MJPEG sink started" connector.name=mjpeg connector.port=7777 connector.path=/stream
level=INFO msg="Connected to MJPEG stream" source.name=mjpeg content-type="multipart/x-mixed-replace; boundary=frame"
```

http://localhost:7777/stream then shows the video, about six frames per second (every fifth frame, `frame_interval: 5`), with any detected face blurred. The anonymization service logs one line per frame, for example `Anonymized 0 face(s) using blur method`. The people in the sample video are small and far from the camera, so few or no faces are detected, particularly with the Haar cascade that the Docker image uses; point the pipeline at a camera or a video with people closer to the camera to see the blurring.

You can also view the stream with `ffplay http://localhost:7777/stream`, or check progress at http://localhost:8090/metrics (`servicegraph_node_events_total`).

Press Ctrl-C to stop Service Graph, and `docker compose down` to stop the containers.

### Testing the Service

Before running the full pipeline, you can test the anonymization service:

```bash
# Start the service
make start

# In another terminal, run tests
make test

# Or test with a specific image
python3 test_service.py path/to/image.jpg
```

**Testing endpoints manually**:

```bash
# Health check
curl http://localhost:8000/health

# Anonymize an image (blur method)
curl -X POST \
  http://localhost:8000/anonymize?method=blur&blur_factor=50 \
  --data-binary @test_image.jpg \
  -H "Content-Type: image/jpeg" \
  -o anonymized.jpg

# Anonymize with pixelation
curl -X POST \
  http://localhost:8000/anonymize?method=pixelate&pixel_size=15 \
  --data-binary @test_image.jpg \
  -H "Content-Type: image/jpeg" \
  -o anonymized_pixelated.jpg

# Get anonymization info (JSON response)
curl -X POST \
  http://localhost:8000/anonymize/info?method=blur \
  --data-binary @test_image.jpg \
  -H "Content-Type: image/jpeg"
```

## Configuration

### Pipeline Configuration

Edit [anonymization-pipeline.yaml](anonymization-pipeline.yaml) to customize the pipeline:

#### MJPEG Source Settings

```yaml
input:
  kind: "mjpeg"
  spec:
    url: "http://localhost:1984/api/stream.mjpeg?src=example"  # MJPEG stream URL
    frame_interval: 5  # Process every Nth frame (1 = all frames)
    read_timeout: 30   # Seconds to wait for the connection or the next frame
```

**Frame Interval Tips**:
- `frame_interval: 1` - Process all frames (highest quality, highest CPU)
- `frame_interval: 5` - Process every 5th frame (good balance)
- `frame_interval: 10` - Process every 10th frame (lower CPU usage)

#### Anonymization Settings

```yaml
flow:
  type: "sequence"
  name: "anonymization-pipeline"
  nodes:
    - type: "service"
      name: "anonymization-service"
      config:
        kind: "http"
        spec:
          url: "http://localhost:8000/anonymize?method=blur&blur_factor=50"
          method: "POST"
          headers:
            Content-Type: "image/jpeg"
```

**Anonymization Methods** (change URL query parameters):
- **blur**: `url: "http://localhost:8000/anonymize?method=blur&blur_factor=50"`
  - `blur_factor`: Controls blur intensity (10-100 recommended)
  - Higher values = more blurring
- **pixelate**: `url: "http://localhost:8000/anonymize?method=pixelate&pixel_size=15"`
  - `pixel_size`: Size of pixels (5-20 recommended)
  - Higher values = more pixelation

#### Output Configuration

The anonymized frames are served as a live MJPEG stream:

```yaml
output:
  kind: "mjpeg"
  spec:
    port: 7777
    path: "/stream"
```

Any number of viewers can connect; a slow viewer misses frames rather than slowing the pipeline down. To save the frames instead, use the `folder` sink, which writes one JPEG file per frame:

```yaml
output:
  kind: "folder"
  spec:
    folder_path: "./output"
    filename_pattern: "frame_{counter}.jpg"
```

## MJPEG Stream Sources

You need an MJPEG stream to process. Here are common options:

### Option 1: IP Camera
Many IP cameras support MJPEG streams:
```yaml
url: "http://camera-ip:8080/video"
```

### Option 2: Webcam with Motion
Install and run [Motion](https://motion-project.github.io/):
```bash
# Install Motion
brew install motion  # macOS
# or
sudo apt-get install motion  # Linux

# Edit /etc/motion/motion.conf
# Set: stream_localhost off

# Run Motion
motion

# Use stream URL
url: "http://localhost:8081/"
```

### Option 3: Webcam with FFmpeg
FFmpeg can serve your webcam as an MJPEG stream over HTTP (`-listen 1` makes it act as the server; the content type tells clients the multipart boundary):
```bash
# macOS
ffmpeg -f avfoundation -framerate 30 -i "0" -f mpjpeg -q:v 5 \
  -content_type "multipart/x-mixed-replace;boundary=ffmpeg" -listen 1 http://localhost:8888/stream

# Linux
ffmpeg -f v4l2 -i /dev/video0 -f mpjpeg -q:v 5 \
  -content_type "multipart/x-mixed-replace;boundary=ffmpeg" -listen 1 http://localhost:8888/stream
```

Then set the pipeline's `url` to `http://localhost:8888/stream`. FFmpeg serves one client and exits when it disconnects, so restart it for each run.

### Option 4: Test with Video File

The `go2rtc` service in `docker-compose.yml` turns a video file into an MJPEG stream. Copy the file into `config/`, add it to [`config/go2rtc.yaml`](config/go2rtc.yaml):

```yaml
streams:
  example: ffmpeg:/config/video.mp4#video=mjpeg
  mine: ffmpeg:/config/my_video.mp4#video=mjpeg
```

and set the pipeline's `url` to `http://localhost:1984/api/stream.mjpeg?src=mine`. The go2rtc web interface at http://localhost:1984 lists the available streams.

## API Reference

### Endpoints

#### `GET /health`
Health check endpoint.

**Response**:
```json
{
  "status": "healthy",
  "detector": "dnn"  // or "haar"
}
```

#### `POST /faces`
Find the faces in the provided image, without changing it.

**Request**:
- Body: Image bytes (JPEG/PNG)

**Response**:
```json
{
  "faces": [[283, 280, 57, 57]],  // [x, y, width, height] of every face, in pixels
  "faces_detected": 1,
  "width": 960,
  "height": 540,
  "status": "success"
}
```

#### `POST /anonymize`
Anonymize faces in the provided image.

**Request**:
- Body: Image bytes (JPEG/PNG)
- Query Parameters:
  - `method`: `blur` or `pixelate` (default: `blur`)
  - `blur_factor`: Blur intensity (default: `50`)
  - `pixel_size`: Pixel size for pixelation (default: `15`)

**Response**: Anonymized image bytes (JPEG)

**Example**:
```bash
curl -X POST \
  "http://localhost:8000/anonymize?method=blur&blur_factor=60" \
  --data-binary @image.jpg \
  -H "Content-Type: image/jpeg" \
  -o output.jpg
```

#### `POST /anonymize/info`
Anonymize image and return JSON with metadata.

**Response**:
```json
{
  "faces_detected": 2,
  "method": "blur",
  "image": "base64_encoded_image...",
  "status": "success"
}
```

## Performance Tuning

### For Real-time Processing

1. **Adjust frame interval**: Process fewer frames
   ```yaml
   frame_interval: 10  # Process every 10th frame
   ```

2. **Reduce image resolution**: Resize before anonymization
   ```yaml
   # Add preprocessing step to resize images
   ```

3. **Use Haar Cascade**: Faster but less accurate
   ```bash
   # Don't download DNN models, service will use Haar Cascade
   ```

4. **Optimize blur factor**: Lower values are faster
   ```yaml
   blur_factor: "25"  # Lower = faster processing
   ```

### For High Accuracy

1. **Use DNN detector**: More accurate face detection
   ```bash
   ./setup.sh  # Downloads DNN models
   ```

2. **Process all frames**:
   ```yaml
   frame_interval: 1
   ```

3. **Higher blur factor**: Better privacy protection
   ```yaml
   blur_factor: "75"
   ```

## Project Structure

```
video-anonymization/
├── anonymization_service.py      # Flask service with face detection
├── anonymization-pipeline.yaml   # Service graph configuration
├── requirements.txt              # Python dependencies
├── setup.sh                      # Environment setup script
├── start_service.sh             # Service start script
├── test_service.py              # Test suite
├── Dockerfile                   # Docker image definition
├── docker-compose.yml           # Docker Compose configuration
├── Makefile                     # Build automation
├── .gitignore                   # Git ignore rules
└── README.md                    # This file
```

## Troubleshooting

### Service won't start

**Error**: `ModuleNotFoundError: No module named 'cv2'`
- **Solution**: Run `make setup` to install dependencies

**Error**: `Address already in use`
- **Solution**: Port 8000 is in use. Kill the process or change the port in `anonymization_service.py`

### Poor detection accuracy

**Issue**: Faces not detected or false positives
- **Solution 1**: Download DNN models with `./setup.sh`
- **Solution 2**: Adjust lighting and camera angle
- **Solution 3**: Ensure faces are clearly visible and frontal

### Slow processing

**Issue**: Pipeline lagging behind stream
- **Solution 1**: Increase `frame_interval` to process fewer frames, or put a queue with `overflow: drop_oldest` in front of the anonymization node so it always works on the latest frame (see [Node queue](../../README.md#node-queue))
- **Solution 2**: Reduce blur factor: `blur_factor: "25"`
- **Solution 3**: Use Haar Cascade instead of DNN
- **Solution 4**: Reduce stream resolution

### No MJPEG stream available

**Issue**: Don't have an MJPEG source for testing
- **Solution**: Start the `go2rtc` service of the Compose file (`docker compose up -d go2rtc`); it serves the sample video as the stream `example`. See [MJPEG Stream Sources](#mjpeg-stream-sources) for cameras and other files.

## Extending the Pipeline

### Add License Plate Detection

Modify `anonymization_service.py` to detect and blur license plates:

```python
# Add license plate detection using OpenCV or pytesseract
def detect_license_plates(image):
    # Your implementation here
    pass

# In anonymize_image function:
plates = detect_license_plates(image)
for (x, y, w, h) in plates:
    image = blur_region(image, x, y, w, h, blur_factor)
```

### Add Custom Preprocessing

Add image preprocessing service to enhance detection:

```yaml
flow:
  type: "sequence"
  name: "anonymization-pipeline"
  nodes:
    - type: "service"
      name: "enhance-image"
      config:
        kind: "http"
        spec:
          url: "http://localhost:8001/enhance"  # Custom enhancement service
          method: "POST"
    - type: "service"
      name: "anonymization-service"
      config:
        kind: "http"
        spec:
          url: "http://localhost:8000/anonymize?method=blur&blur_factor=50"
          method: "POST"
```

### Add Webhook Integration

Modify the anonymization service to send webhook alerts when faces are detected, or create a separate notification service in the pipeline chain.

## Use Cases

- **Privacy Protection**: Anonymize faces in public surveillance footage
- **Content Moderation**: Blur faces in user-generated content before review
- **Research**: De-identify participants in video research studies
- **Live Streaming**: Protect bystander privacy in live streams
- **Archive Processing**: Batch anonymize historical video archives

## Security and Privacy Considerations

- **Local Processing**: All processing happens locally, no data sent to cloud
- **No Persistent Storage**: Service doesn't store images by default
- **Configurable Output**: Control where anonymized frames are saved
- **Audit Logging**: Add logging to track processing activities
- **Access Control**: Deploy behind authentication/authorization layer for production

## License

This example is part of the digitalhub-servicegraph project. See the parent repository for license information.

## Contributing

Contributions are welcome! Areas for improvement:
- Additional anonymization methods (masking, blacking out)
- Support for other object detection (license plates, logos)
- Performance optimizations
- Additional test cases
- Documentation improvements

## Support

For issues and questions:
- Check the [main repository README](../../README.md)
- Review the [service graph documentation](../../README.md#template-processing)
- Open an issue in the GitHub repository

## Acknowledgments

- OpenCV for computer vision capabilities
- Flask for the HTTP service framework
- digitalhub-servicegraph for the streaming framework
