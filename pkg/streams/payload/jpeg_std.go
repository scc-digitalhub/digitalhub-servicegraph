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

// decodeImage decodes an encoded image (JPEG or PNG). An image whose header
// declares more pixels than the limit is refused before anything is
// allocated (see SetMaxImagePixels).
func decodeImage(data []byte) (image.Image, error) {
	return decodeStandard(data)
}
