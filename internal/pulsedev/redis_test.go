//go:build e2e

// Package pulsedev verifies the in-process Redis used by generated acceptance
// suites against the same Pulse library as the Highbay runtime.
package pulsedev

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/goadesign/highbay/internal/depinstall"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/pulse/pool"
	"goa.design/pulse/streaming"
	"goa.design/pulse/streaming/options"
)

// observedJob records the business worker's start and stop callbacks.
type observedJob struct {
	started chan *pool.Job
	stopped chan string
}

// TestPulseStreamReclaimsAndAcknowledges checks the real Pulse Lua intake and
// reclaim path, followed by acknowledgement of the reclaimed delivery.
func TestPulseStreamReclaimsAndAcknowledges(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	client := startRedis(t)

	stream, err := streaming.NewStream("order-events", client)
	require.NoError(t, err)
	sink, err := stream.NewSink(ctx, "orders",
		options.WithSinkStartAtOldest(),
		options.WithSinkBlockDuration(10*time.Millisecond),
		options.WithSinkAckGracePeriod(80*time.Millisecond),
	)
	require.NoError(t, err)
	defer func() { assert.NoError(t, sink.Close(t.Context())) }()
	deliveries := sink.Subscribe()
	_, err = stream.Add(ctx, "order.placed", []byte("order-1"))
	require.NoError(t, err)
	var first *streaming.Event
	select {
	case first = <-deliveries:
	case <-ctx.Done():
		t.Fatal("Pulse did not deliver the published event")
	}
	require.NotNil(t, first)
	assert.Equal(t, "order.placed", first.EventName)

	select {
	case delivery := <-deliveries:
		require.NotNil(t, delivery)
		assert.Equal(t, first.ID, delivery.ID)
		assert.Equal(t, first.Payload, delivery.Payload)
		require.NoError(t, sink.Ack(ctx, delivery))
	case <-ctx.Done():
		t.Fatal("Pulse did not reclaim the unacknowledged event")
	}
}

// TestPulsePoolDispatchesAndStopsJob uses a worker and a client-only node to
// prove that dispatch-ready Redis semantics reach the job handler in this
// standalone Redis, including release of the job's ownership.
func TestPulsePoolDispatchesAndStopsJob(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	client := startRedis(t)

	workerNode, err := pool.AddNode(ctx, "refund-jobs", client,
		pool.WithJobSinkBlockDuration(10*time.Millisecond))
	require.NoError(t, err)
	defer func() { assert.NoError(t, workerNode.Close(t.Context())) }()
	dispatcher, err := pool.AddNode(ctx, "refund-jobs", client, pool.WithClientOnly())
	require.NoError(t, err)
	defer func() { assert.NoError(t, dispatcher.Close(t.Context())) }()

	handler := observedJob{started: make(chan *pool.Job, 1), stopped: make(chan string, 1)}
	_, err = workerNode.AddWorker(ctx, &handler)
	require.NoError(t, err)
	require.NoError(t, dispatcher.DispatchJob(ctx, "refund-1", []byte("refund order-1")))
	select {
	case job := <-handler.started:
		assert.Equal(t, "refund-1", job.Key)
		assert.Equal(t, []byte("refund order-1"), job.Payload)
	case <-ctx.Done():
		t.Fatal("Pulse did not hand the submitted job to the worker")
	}
	require.NoError(t, dispatcher.StopJob(ctx, "refund-1"))
	select {
	case key := <-handler.stopped:
		assert.Equal(t, "refund-1", key)
	case <-ctx.Done():
		t.Fatal("Pulse did not release the accepted job")
	}
}

// startRedis starts a native, private Redis and closes it after the test.
func startRedis(t *testing.T) *redis.Client {
	t.Helper()
	executable, err := depinstall.ResolveBuildTools(t.Context(), "", depinstall.Redis, depinstall.Options{})
	if errors.Is(err, depinstall.ErrRedisUnavailable) && os.Getenv("CI") != "true" {
		t.Skip(err)
	}
	require.NoError(t, err)
	server, err := Start(t.Context(), executable, t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, server.Close()) })
	options := server.ClientOptions()
	client := redis.NewClient(&options)
	t.Cleanup(func() { assert.NoError(t, client.Close()) })
	return client
}

func (h *observedJob) Start(job *pool.Job) error {
	h.started <- job
	return nil
}

func (h *observedJob) Stop(key string) error {
	h.stopped <- key
	return nil
}
