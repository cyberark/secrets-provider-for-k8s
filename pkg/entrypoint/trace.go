package entrypoint

import (
	"context"
	"os"

	"github.com/cyberark/conjur-authn-k8s-client/pkg/log"
	"github.com/cyberark/conjur-opentelemetry-tracer/pkg/trace"
)

func getTracerConfig(podAnnotations map[string]string) (trace.TracerProviderType, string) {
	// First try to get the tracer config from annotations
	log.Debug("Getting tracer config from annotations")
	traceType, jaegerUrl := getTracerConfigFromAnnotations(podAnnotations)

	// If no tracer is specified in annotations, get it from environment variables
	if traceType == trace.NoopProviderType {
		log.Debug("Getting tracer config from environment variables")
		traceType, jaegerUrl = getTracerConfigFromEnv()
	}

	log.Debug("Tracer config: ", traceType, jaegerUrl)
	return traceType, jaegerUrl
}

func getTracerConfigFromEnv() (trace.TracerProviderType, string) {
	jaegerURL := os.Getenv("JAEGER_COLLECTOR_URL")
	if jaegerURL != "" {
		return trace.JaegerProviderType, jaegerURL
	}
	if os.Getenv("LOG_TRACES") == "true" {
		return trace.ConsoleProviderType, ""
	}
	return trace.NoopProviderType, ""
}

func getTracerConfigFromAnnotations(podAnnotations map[string]string) (trace.TracerProviderType, string) {
	jaegerURL := podAnnotations[envAnnotationsConversion["JAEGER_COLLECTOR_URL"]]
	if jaegerURL != "" {
		return trace.JaegerProviderType, jaegerURL
	}

	if podAnnotations[envAnnotationsConversion["LOG_TRACES"]] == "true" {
		return trace.ConsoleProviderType, ""
	}
	return trace.NoopProviderType, ""
}

// Create a TracerProvider, Tracer, and top-level (parent) Span
func createTracer(tracerType trace.TracerProviderType,
	tracerURL string) (context.Context, trace.Tracer, func(context.Context), error) {

	var tp trace.TracerProvider
	var span trace.Span

	// Create a background context for tracing
	ctx, cancel := context.WithCancel(context.Background())

	cleanupFunc := func(ctx context.Context) {
		if span != nil {
			span.End()
		}
		if tp != nil {
			// Best effort: there's nothing left to do if flushing traces fails on exit
			_ = tp.Shutdown(ctx)
		}
		cancel()
	}

	// Create a TracerProvider
	tp, err := trace.NewTracerProvider(tracerType, trace.SetGlobalProvider, trace.TracerProviderConfig{
		TracerName:        tracerName,
		TracerService:     tracerService,
		TracerEnvironment: tracerEnvironment,
		TracerID:          tracerID,
		CollectorURL:      tracerURL,
		ConsoleWriter:     os.Stdout,
	})

	if err != nil {
		log.Error(err.Error())
		return ctx, nil, cleanupFunc, err
	}

	// Create a Tracer and a top-level trace Span
	tracer := tp.Tracer(tracerName)
	ctx, span = tracer.Start(ctx, "main")
	return ctx, tracer, cleanupFunc, err
}
