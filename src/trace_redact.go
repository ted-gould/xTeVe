package src

import (
	"context"
	"slices"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
)

// urlFullKey is the semantic-convention attribute otelhttp sets on client
// spans. It holds the whole request URL, query string included.
const urlFullKey = attribute.Key("url.full")

// redactingTracerProvider is handed to otelhttp so that the URL it records on
// outgoing request spans goes through redactURL. otelhttp strips userinfo but
// keeps query parameters, where providers put their tokens. It resolves the
// global provider on every span start, so tracing set up after the HTTP
// client was built is still honoured.
type redactingTracerProvider struct {
	embedded.TracerProvider
}

func (redactingTracerProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return redactingTracer{name: name, opts: opts}
}

type redactingTracer struct {
	embedded.Tracer
	name string
	opts []trace.TracerOption
}

func (t redactingTracer) Start(ctx context.Context, spanName string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	ctx, span := otel.GetTracerProvider().Tracer(t.name, t.opts...).Start(ctx, spanName, opts...)
	wrapped := redactingSpan{Span: span}
	return trace.ContextWithSpan(ctx, wrapped), wrapped
}

// redactingSpan redacts url.full before passing attributes to the real span.
type redactingSpan struct {
	trace.Span
}

func (s redactingSpan) SetAttributes(kv ...attribute.KeyValue) {
	s.Span.SetAttributes(redactURLAttributes(kv)...)
}

// redactURLAttributes returns kv with any url.full value passed through
// redactURL. The input slice is not modified.
func redactURLAttributes(kv []attribute.KeyValue) []attribute.KeyValue {
	i := slices.IndexFunc(kv, func(a attribute.KeyValue) bool { return a.Key == urlFullKey })
	if i == -1 {
		return kv
	}
	out := slices.Clone(kv)
	for ; i < len(out); i++ {
		if out[i].Key == urlFullKey {
			out[i] = urlFullKey.String(redactURL(out[i].Value.AsString()))
		}
	}
	return out
}
