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

// DefaultMaxBoxes is the default bound on the number of boxes one operation
// takes for one event.
const DefaultMaxBoxes = 1024

// boxOptions says how boxes are written, and how many an operation takes.
type boxOptions struct {
	// Format is "xyxy" (default) or "xywh", for boxes given as lists.
	Format string `json:"format,omitempty"`
	// Normalized says the coordinates are fractions of the size of the
	// image (0 to 1) and not pixels.
	Normalized bool `json:"normalized,omitempty"`
	// MaxBoxes bounds the number of boxes of one event (default 1024): an
	// expression could otherwise make one event produce any number of
	// crops. More is an error of the event.
	MaxBoxes int `json:"max_boxes,omitempty"`
}

func (o *boxOptions) validate() error {
	switch o.Format {
	case "":
		o.Format = formatXYXY
	case formatXYXY, formatXYWH:
	default:
		return fmt.Errorf("format must be %q or %q", formatXYXY, formatXYWH)
	}
	if o.MaxBoxes < 0 {
		return errors.New("max_boxes must not be negative")
	}
	if o.MaxBoxes == 0 {
		o.MaxBoxes = DefaultMaxBoxes
	}
	return nil
}

// parseBox reads a box: a list of four numbers in the given format, or a map
// with the keys xmin, ymin, xmax, ymax; x1, y1, x2, y2; or x, y and width,
// height (or w, h). A box whose coordinates are not finite numbers, or whose
// right or bottom edge comes before its left or top edge (a negative width or
// height), is an error: such a box is a mistake upstream, not a rectangle.
func parseBox(value any, format string) (box, error) {
	b, err := readBox(value, format)
	if err != nil {
		return box{}, err
	}
	for _, v := range []float64{b.x0, b.y0, b.x1, b.y1} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return box{}, errors.New("the box has a coordinate that is not a number")
		}
	}
	if b.x1 < b.x0 || b.y1 < b.y0 {
		return box{}, fmt.Errorf("the box [%g, %g, %g, %g] has its right or bottom edge before its left or top edge "+
			"(boxes in format %q are [left, top, right, bottom]; in format %q, [left, top, width, height])",
			b.x0, b.y0, b.x1, b.y1, formatXYXY, formatXYWH)
	}
	return b, nil
}

// readBox reads the coordinates of a box (see parseBox).
func readBox(value any, format string) (box, error) {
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
		return box{}, errors.New("a box given as a map has the keys xmin, ymin, xmax, ymax; x1, y1, x2, y2; or x, y, width, height (or w, h)")
	}
	return box{}, fmt.Errorf("a box is a list of 4 numbers or a map, got %T", value)
}

// parseBoxes reads a list of boxes. A single box is a list of one. More than
// options.MaxBoxes boxes is an error.
func parseBoxes(value any, options boxOptions) ([]box, error) {
	format := options.Format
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
	if options.MaxBoxes > 0 && len(list) > options.MaxBoxes {
		return nil, fmt.Errorf("there are %d boxes, more than max_boxes (%d)", len(list), options.MaxBoxes)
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
	// A coordinate far outside the image is brought to just outside it
	// before it becomes an integer: the conversion of a float beyond the
	// range of int differs between processors.
	pixel := func(v float64, size int) int {
		return int(math.Round(math.Max(-1, math.Min(v, float64(size)+1))))
	}
	w, h := bounds.Dx(), bounds.Dy()
	r := image.Rectangle{
		Min: image.Point{X: pixel(x0, w), Y: pixel(y0, h)},
		Max: image.Point{X: pixel(x1, w), Y: pixel(y1, h)},
	}.Add(bounds.Min).Intersect(bounds)
	if r.Empty() {
		return image.Rectangle{}, fmt.Errorf("the box [%g, %g, %g, %g] covers no pixel of the %dx%d image", b.x0, b.y0, b.x1, b.y1, bounds.Dx(), bounds.Dy())
	}
	return r, nil
}
