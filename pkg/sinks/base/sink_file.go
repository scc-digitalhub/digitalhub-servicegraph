// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package base

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

type Configuration struct {
	FileName string `json:"file_name"`
}

// FileSink represents an outbound connector that writes streaming data
// to a file.
type FileSink struct {
	fileName string
	in       chan any
	done     chan struct{}
}

var _ streams.Sink = (*FileSink)(nil)

// NewFileSink returns a new FileSink connector.
func NewFileSink(fileName string) *FileSink {
	fileSink := &FileSink{
		fileName: fileName,
		in:       make(chan any),
		done:     make(chan struct{}),
	}

	// asynchronously process stream data
	go fileSink.process()

	return fileSink
}

// process reads data from the input channel and writes it to the file.
func (fs *FileSink) process() {
	defer close(fs.done)

	file, err := os.Create(fs.fileName)
	if err != nil {
		slog.Error("Failed to create file",
			slog.String("name", fs.fileName),
			slog.Any("error", err))

		// discard buffered input elements
		drainChan(fs.in)

		return
	}

	defer func() {
		if err := file.Close(); err != nil {
			slog.Error("Failed to close file",
				slog.String("name", fs.fileName),
				slog.Any("error", err))
		}
	}()

	for element := range fs.in {
		var stringElement string
		switch v := element.(type) {
		case string:
			stringElement = v
		case []byte:
			stringElement = string(v)
		case fmt.Stringer:
			stringElement = v.String()
		case streams.Event:
			util.FinalizeOTelSpans(v.GetContext())
			stringElement = string(v.GetBody())
		default:
			slog.Warn("Discarded stream element",
				slog.String("type", fmt.Sprintf("%T", v)))
			continue
		}

		_, err := file.WriteString(stringElement)
		// Write the processed string element to the file. Use the specified
		// retry function to retry if an error occurs.
		// If failed to write, cancel the source context, drain the input
		// channel and terminate the stream processing.
		if err != nil {
			slog.Error("Failed to write to file",
				slog.String("name", fs.fileName),
				slog.Any("error", err))

			// discard buffered input elements
			drainChan(fs.in)
		}
	}
}

// In returns the input channel of the FileSink connector.
func (fs *FileSink) In() chan<- any {
	return fs.in
}

// AwaitCompletion blocks until the FileSink has completed processing and
// flushing all data to the file.
func (fs *FileSink) AwaitCompletion() {
	<-fs.done
}

func init() {
	sinks.RegistrySingleton.Register("file", &FileProcessor{})
}

type FileProcessor struct {
	sinks.Converter
	sinks.Validator
}

func (c *FileProcessor) Convert(output model.OutputSpec) (streams.Sink, error) {
	conf, err := parseFileConfiguration(output.Spec)
	if err != nil {
		return nil, err
	}
	return NewFileSink(conf.FileName), nil
}

func (c *FileProcessor) Validate(spec model.OutputSpec) error {
	_, err := parseFileConfiguration(spec.Spec)
	return err
}

// parseFileConfiguration is the single entry point turning a sink spec into
// a Configuration (strict decode and validation), shared by Validate and
// Convert.
func parseFileConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.FileName == "" {
		return nil, fmt.Errorf("file_name is required for file sink")
	}
	return conf, nil
}
