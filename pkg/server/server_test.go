package server

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	logger "github.com/cyberark/conjur-authn-k8s-client/pkg/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerHealthAndReadiness(t *testing.T) {
	server, err := NewServer("")
	require.NoError(t, err)
	server.Start()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	baseURL := "http://" + server.Address()
	client := &http.Client{Timeout: 200 * time.Millisecond}

	assert.Eventually(t, func() bool {
		resp, reqErr := client.Get(baseURL + "/healthz")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Second, 20*time.Millisecond)

	assert.Eventually(t, func() bool {
		resp, reqErr := client.Get(baseURL + "/readyz")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	}, 2*time.Second, 20*time.Millisecond)

	server.SetReady(true)

	assert.Eventually(t, func() bool {
		resp, reqErr := client.Get(baseURL + "/readyz")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Second, 20*time.Millisecond)
}

// syncBuffer is a bytes.Buffer that's safe to write from the server goroutine
// while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestServerLogsServeError(t *testing.T) {
	var errBuffer syncBuffer
	origErrorLogger := logger.ErrorLogger
	logger.ErrorLogger = log.New(&errBuffer, "", 0)
	defer func() { logger.ErrorLogger = origErrorLogger }()

	server, err := NewServer("127.0.0.1:0")
	require.NoError(t, err)
	// Closing the listener makes Serve fail with an error other than ErrServerClosed
	require.NoError(t, server.listener.Close())
	server.Start()

	assert.Eventually(t, func() bool {
		return strings.Contains(errBuffer.String(), "CSPFK101E")
	}, 2*time.Second, 20*time.Millisecond)
}

func TestServerLogsOnlyStatusChanges(t *testing.T) {
	var infoBuffer syncBuffer
	origInfoLogger := logger.InfoLogger
	logger.InfoLogger = log.New(&infoBuffer, "", 0)
	defer func() { logger.InfoLogger = origInfoLogger }()

	server, err := NewServer("127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = server.listener.Close() }()

	server.SetReady(false)
	server.SetReady(true)
	server.SetReady(true)
	server.SetReady(false)
	server.SetHealthy(true)
	server.SetHealthy(true)

	assert.Equal(t, 1, strings.Count(infoBuffer.String(), "ready status changed to true"))
	assert.Equal(t, 1, strings.Count(infoBuffer.String(), "ready status changed to false"))
	assert.Equal(t, 1, strings.Count(infoBuffer.String(), "healthy status changed to true"))
}
