// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

//go:build !libjpegturbo

package payload

import (
	"bytes"
	"image"
	"image/jpeg"
)

// JPEGCodec names the JPEG implementation this binary was built with: "go",
// the standard library, or "libjpeg-turbo" (build tag libjpegturbo).
const JPEGCodec = "go"

// EncodeJPEG encodes an image as a JPEG of the given quality (1 to 100).
func EncodeJPEG(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeImage decodes an encoded image (JPEG or PNG).
func decodeImage(data []byte) (image.Image, error) {
	decoded, _, err := image.Decode(bytes.NewReader(data))
	return decoded, err
}
