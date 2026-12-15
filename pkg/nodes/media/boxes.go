// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"errors"
	"fmt"
	"image"
	"math"
)

// Box formats: what the four numbers of a box given as a list are.
const (
	formatXYXY = "xyxy" // left, top, right, bottom
	formatXYWH = "xywh" // left, top, width, height
)

// box is a rectangle of an image, in pixels or as fractions of its size.
type box struct {
	x0, y0, x1, y1 float64
}

// boxOptions says how boxes are written.
type boxOptions struct {
	// Format is "xyxy" (default) or "xywh", for boxes given as lists.
	Format string `json:"format,omitempty"`
	// Normalized says the coordinates are fractions of the size of the
	// image (0 to 1) and not pixels.
	Normalized bool `json:"normalized,omitempty"`
}

func (o *boxOptions) validate() error {
	switch o.Format {
	case "":
		o.Format = formatXYXY
	case formatXYXY, formatXYWH:
	default:
		return fmt.Errorf("format must be %q or %q", formatXYXY, formatXYWH)
	}
	return nil
}

// parseBox reads a box: a list of four numbers in the given format, or a map
// with the keys xmin, ymin, xmax, ymax; x1, y1, x2, y2; or x, y and width,
// height (or w, h).
func parseBox(value any, format string) (box, error) {
	switch v := value.(type) {
	case []any:
		if len(v) != 4 {
			return box{}, fmt.Errorf("a box is a list of 4 numbers, got %d", len(v))
		}
		var n [4]float64
		for i, element := range v {
			f, ok := number(element)
			if !ok {
				return box{}, fmt.Errorf("a box is a list of 4 numbers, element %d is not a number", i)
			}
			n[i] = f
		}
		if format == formatXYWH {
			return box{n[0], n[1], n[0] + n[2], n[1] + n[3]}, nil
		}
		return box{n[0], n[1], n[2], n[3]}, nil
	case map[string]any:
		get := func(keys ...string) (float64, bool) {
			for _, key := range keys {
				if f, ok := number(v[key]); ok {
					return f, true
				}
			}
			return 0, false
		}
		if x0, ok := get("xmin", "x1"); ok {
			y0, ok1 := get("ymin", "y1")
			x1, ok2 := get("xmax", "x2")
			y1, ok3 := get("ymax", "y2")
			if ok1 && ok2 && ok3 {
				return box{x0, y0, x1, y1}, nil
			}
		}
		if x, ok := get("x"); ok {
			y, ok1 := get("y")
			w, ok2 := get("width", "w")
			h, ok3 := get("height", "h")
			if ok1 && ok2 && ok3 {
				return box{x, y, x + w, y + h}, nil
			}
		}
		return box{}, errors.New("a box given as a map has the keys xmin, ymin, xmax, ymax; x1, y1, x2, y2; or x, y, width, height")
	}
	return box{}, fmt.Errorf("a box is a list of 4 numbers or a map, got %T", value)
}

// parseBoxes reads a list of boxes. A single box is a list of one.
func parseBoxes(value any, format string) ([]box, error) {
	list, ok := value.([]any)
	if !ok {
		if _, isMap := value.(map[string]any); isMap {
			b, err := parseBox(value, format)
			if err != nil {
				return nil, err
			}
			return []box{b}, nil
		}
		return nil, fmt.Errorf("expected a list of boxes, got %T", value)
	}
	// A list of four numbers is one box, not four.
	if len(list) == 4 {
		if _, isNumber := number(list[0]); isNumber {
			b, err := parseBox(list, format)
			if err != nil {
				return nil, err
			}
			return []box{b}, nil
		}
	}
	boxes := make([]box, len(list))
	for i, element := range list {
		b, err := parseBox(element, format)
		if err != nil {
			return nil, fmt.Errorf("box %d: %w", i, err)
		}
		boxes[i] = b
	}
	return boxes, nil
}

// rect returns the pixels of an image of the given bounds the box covers:
// its coordinates rounded to whole pixels and cut to the image. A box that
// covers no pixel of the image is an error.
func (b box) rect(bounds image.Rectangle, normalized bool) (image.Rectangle, error) {
	x0, y0, x1, y1 := b.x0, b.y0, b.x1, b.y1
	if normalized {
		w, h := float64(bounds.Dx()), float64(bounds.Dy())
		x0, y0, x1, y1 = x0*w, y0*h, x1*w, y1*h
	}
	for _, v := range []float64{x0, y0, x1, y1} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return image.Rectangle{}, errors.New("the box has a coordinate that is not a number")
		}
	}
	r := image.Rect(int(math.Round(x0)), int(math.Round(y0)), int(math.Round(x1)), int(math.Round(y1))).
		Add(bounds.Min).Intersect(bounds)
	if r.Empty() {
		return image.Rectangle{}, fmt.Errorf("the box [%g, %g, %g, %g] covers no pixel of the %dx%d image", b.x0, b.y0, b.x1, b.y1, bounds.Dx(), bounds.Dy())
	}
	return r, nil
}
