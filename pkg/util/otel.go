// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"errors"
	"mime"
	"os"
	"strconv"

	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	defaultServiceName            = "servicegraph"
	OtelTracesExporterKey         = "OTEL_TRACES_EXPORTER"
	OtelExporterOtlpEndpointKey   = "OTEL_EXPORTER_OTLP_ENDPOINT"
	OtelServiceNameKey            = "OTEL_SERVICE_NAME"
	ResponceBodyValueAttributeKey = "http.response.body.value"
	RequestBodyValueAttributeKey  = "http.request.body.value"
)

// IsOTelTracingEnabled checks whether OpenTelemetry is enabled via environment variables.
func IsOTelTracingEnabled() bool {
	// For simplicity, we consider OTel enabled if theOTEL_TRACES_EXPORTER is defined and OTEL_EXPORTER_OTLP_ENDPOINT env var is set.
	exporter := os.Getenv(OtelTracesExporterKey)
	if exporter == "" || exporter == "none" || exporter == "otlp" && os.Getenv(OtelExporterOtlpEndpointKey) == "" {
		return false
	}
	return true
}

// setupOTelSDK bootstraps the OpenTelemetry pipeline.
// If it does not return an error, make sure to call shutdown for proper cleanup.
func SetupOTelSDK(ctx context.Context) (func(context.Context) error, error) {
	var shutdownFuncs []func(context.Context) error
	var err error

	// shutdown calls cleanup functions registered via shutdownFuncs.
	// The errors from the calls are joined.
	// Each registered cleanup will be invoked once.
	shutdown := func(ctx context.Context) error {
		var err error
		for _, fn := range shutdownFuncs {
			err = errors.Join(err, fn(ctx))
		}
		shutdownFuncs = nil
		return err
	}

	// Set up propagator.
	prop := newPropagator()
	otel.SetTextMapPropagator(prop)

	name := os.Getenv(OtelServiceNameKey)
	if name == "" {
		name = defaultServiceName
	}
	// The service name is added without a schema URL of its own: the merged
	// resource then takes the schema of resource.Default(), i.e. the one the
	// SDK was built with. Naming a schema here would make the merge fail
	// ("conflicting Schema URL") whenever the SDK is upgraded to a newer one.
	r, err := resource.Merge(
		resource.Default(),
		resource.NewSchemaless(semconv.ServiceName(name)),
	)
	if err != nil {
		return shutdown, err
	}

	// Set up trace provider.
	exp, err := newTraceExporter(ctx)
	if err != nil {
		return shutdown, err
	}
	tracerProvider := newTracerProvider(r, exp)
	// Shutting the provider down exports the spans still waiting in its
	// batch; without it the spans of the last few seconds are lost on exit.
	shutdownFuncs = append(shutdownFuncs, tracerProvider.Shutdown)
	otel.SetTracerProvider(tracerProvider)

	metricReader, err := newMetricExporter(ctx)
	if err != nil {
		return shutdown, err
	}

	meterProvider, err := newMeterProvider(r, metricReader)
	if err != nil {
		return shutdown, err
	}
	shutdownFuncs = append(shutdownFuncs, meterProvider.Shutdown)
	otel.SetMeterProvider(meterProvider)

	return shutdown, err
}

// FinalizeOTelSpans ends the span associated with the provided context, if any.
func FinalizeOTelSpans(ctx context.Context) {
	if !IsOTelTracingEnabled() {
		return
	}
	span := oteltrace.SpanFromContext(ctx)
	if span != nil {
		span.End()
	}
}

// EndSpan ends the span carried by ctx. It is safe to call when ctx carries
// no span (or tracing is off) and when the span has already ended.
func EndSpan(ctx context.Context) {
	if ctx != nil {
		oteltrace.SpanFromContext(ctx).End()
	}
}

func AddResponseToSpan(ctx context.Context, body []byte, contentType string) {
	addAttrToSpan(ctx, body, contentType, ResponceBodyValueAttributeKey)
}
func AddRequestToSpan(ctx context.Context, body []byte, contentType string) {
	addAttrToSpan(ctx, body, contentType, RequestBodyValueAttributeKey)
}

// TraceBodiesKey is the environment variable that enables recording request
// and response bodies as span attributes.
const TraceBodiesKey = "TRACE_BODIES"

// maxTracedBody caps the body recorded in a span attribute.
const maxTracedBody = 8 * 1024

// TraceBodiesEnabled reports whether request and response bodies are recorded
// in spans. They are not by default: bodies can be large and often contain
// personal or confidential data that should not end up in a tracing backend.
// Set TRACE_BODIES=true to record them (text bodies only, truncated).
func TraceBodiesEnabled() bool {
	enabled, _ := strconv.ParseBool(os.Getenv(TraceBodiesKey))
	return enabled
}

func addAttrToSpan(ctx context.Context, body []byte, contentType string, attributeKey string) {
	if !IsOTelTracingEnabled() || !TraceBodiesEnabled() {
		return
	}
	if len(body) == 0 {
		return
	}
	span := oteltrace.SpanFromContext(ctx)
	if span != nil && isTextContentType(contentType) {
		if len(body) > maxTracedBody {
			body = body[:maxTracedBody]
		}
		span.SetAttributes(attribute.String(attributeKey, string(body)))
	}
}

// isTextContentType reports whether a body of this content type is text that
// can be recorded in a span. Parameters (charset and so on) are ignored.
func isTextContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	switch mediaType {
	case "text/plain", "application/json", "application/xml", "application/x-www-form-urlencoded":
		return true
	}
	return false
}

func newPropagator() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	)
}

// newExporter creates an exporter based on the value of the OTEL_TRACES_EXPORTER env vars.
func newTraceExporter(ctx context.Context) (trace.SpanExporter, error) {
	return autoexport.NewSpanExporter(ctx)
}

func newTracerProvider(r *resource.Resource, exp trace.SpanExporter) *trace.TracerProvider {

	return trace.NewTracerProvider(
		trace.WithBatcher(exp),
		trace.WithResource(r),
	)
}

// newMetricExporter creates a metric reader based on the value of the OTEL_METRICS_EXPORTER env vars.
func newMetricExporter(ctx context.Context) (metric.Reader, error) {
	// enc := json.NewEncoder(os.Stdout)
	// enc.SetIndent("", "  ")
	// exp, err := stdoutmetric.New(
	// 	stdoutmetric.WithEncoder(enc),
	// 	stdoutmetric.WithoutTimestamps(),
	// )
	// if err != nil {
	// 	panic(err)
	// }
	// return metric.NewPeriodicReader(exp), nil
	return autoexport.NewMetricReader(ctx)
}

func newMeterProvider(r *resource.Resource, metricReader metric.Reader) (*metric.MeterProvider, error) {

	meterProvider := metric.NewMeterProvider(
		metric.WithResource(r),
		metric.WithReader(metricReader),
	)
	return meterProvider, nil
}
