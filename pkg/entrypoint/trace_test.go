package entrypoint

import (
	"testing"

	"github.com/cyberark/conjur-opentelemetry-tracer/pkg/trace"
	"github.com/stretchr/testify/assert"
)

func TestGetTracerConfigFromEnv(t *testing.T) {
	testCases := []struct {
		description       string
		environment       map[string]string
		expectedType      trace.TracerProviderType
		expectedJaegerURL string
	}{
		{
			description:       "Jaeger config",
			environment:       map[string]string{"JAEGER_COLLECTOR_URL": "http://jaeger:14268/api/traces"},
			expectedType:      trace.JaegerProviderType,
			expectedJaegerURL: "http://jaeger:14268/api/traces",
		},
		{
			description:       "Console config",
			environment:       map[string]string{"LOG_TRACES": "true"},
			expectedType:      trace.ConsoleProviderType,
			expectedJaegerURL: "",
		},
		{
			description: "Jaeger priority over Console",
			environment: map[string]string{
				"JAEGER_COLLECTOR_URL": "http://jaeger:14268/api/traces",
				"LOG_TRACES":           "true",
			},
			expectedType:      trace.JaegerProviderType,
			expectedJaegerURL: "http://jaeger:14268/api/traces",
		},
		{
			description:       "Noop default",
			environment:       map[string]string{},
			expectedType:      trace.NoopProviderType,
			expectedJaegerURL: "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			for k, v := range tc.environment {
				t.Setenv(k, v)
			}

			tracerType, jaegerURL := getTracerConfigFromEnv()

			assert.Equal(t, tc.expectedType, tracerType)
			assert.Equal(t, tc.expectedJaegerURL, jaegerURL)
		})
	}
}

func TestGetTracerConfigFromAnnotations(t *testing.T) {
	testCases := []struct {
		description       string
		annotations       map[string]string
		expectedType      trace.TracerProviderType
		expectedJaegerURL string
	}{
		{
			description:       "Jaeger config",
			annotations:       map[string]string{"conjur.org/jaeger-collector-url": "http://jaeger:14268/api/traces"},
			expectedType:      trace.JaegerProviderType,
			expectedJaegerURL: "http://jaeger:14268/api/traces",
		},
		{
			description:       "Console config",
			annotations:       map[string]string{"conjur.org/log-traces": "true"},
			expectedType:      trace.ConsoleProviderType,
			expectedJaegerURL: "",
		},
		{
			description: "Jaeger priority over Console",
			annotations: map[string]string{
				"conjur.org/jaeger-collector-url": "http://jaeger:14268/api/traces",
				"conjur.org/log-traces":           "true",
			},
			expectedType:      trace.JaegerProviderType,
			expectedJaegerURL: "http://jaeger:14268/api/traces",
		},
		{
			description:       "Noop default",
			annotations:       map[string]string{},
			expectedType:      trace.NoopProviderType,
			expectedJaegerURL: "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			tracerType, jaegerURL := getTracerConfigFromAnnotations(tc.annotations)

			assert.Equal(t, tc.expectedType, tracerType)
			assert.Equal(t, tc.expectedJaegerURL, jaegerURL)
		})
	}

	t.Run("Noop when there are no annotations", func(t *testing.T) {
		tracerType, jaegerURL := getTracerConfigFromAnnotations(nil)
		assert.Equal(t, int(trace.NoopProviderType), int(tracerType))
		assert.Equal(t, "", jaegerURL)
	})
}

func TestGetTracerConfig(t *testing.T) {
	testCases := []struct {
		description       string
		annotations       map[string]string
		environment       map[string]string
		expectedType      trace.TracerProviderType
		expectedJaegerURL string
	}{
		{
			description:       "annotation priority",
			annotations:       map[string]string{"conjur.org/jaeger-collector-url": "http://annotation:14268"},
			environment:       map[string]string{"JAEGER_COLLECTOR_URL": "http://env:14268"},
			expectedType:      trace.JaegerProviderType,
			expectedJaegerURL: "http://annotation:14268",
		},
		{
			description:       "env fallback",
			annotations:       map[string]string{},
			environment:       map[string]string{"JAEGER_COLLECTOR_URL": "http://env:14268"},
			expectedType:      trace.JaegerProviderType,
			expectedJaegerURL: "http://env:14268",
		},
		{
			description:       "Noop default",
			annotations:       map[string]string{},
			environment:       map[string]string{},
			expectedType:      trace.NoopProviderType,
			expectedJaegerURL: "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			for k, v := range tc.environment {
				t.Setenv(k, v)
			}

			tracerType, jaegerURL := getTracerConfig(tc.annotations)

			assert.Equal(t, tc.expectedType, tracerType)
			assert.Equal(t, tc.expectedJaegerURL, jaegerURL)
		})
	}
}

func TestCreateTracer(t *testing.T) {
	testCases := []struct {
		description string
		tracerType  trace.TracerProviderType
	}{
		{"Noop", trace.NoopProviderType},
		{"Console", trace.ConsoleProviderType},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			ctx, tracer, cleanup, err := createTracer(tc.tracerType, "")
			defer cleanup(ctx)

			assert.NoError(t, err)
			assert.NotNil(t, ctx)
			assert.NotNil(t, tracer)
			assert.NotNil(t, cleanup)
		})
	}
}
