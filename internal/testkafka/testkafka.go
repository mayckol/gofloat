//go:build integration

// Package testkafka gives an integration test a single-node Kafka (KRaft) of its own, which the test can
// stop and start again to cause an outage.
package testkafka

import (
	"context"
	"net"
	"testing"
	"time"

	dockercontainer "github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Image is the Kafka image of the compose stack.
const Image = "apache/kafka:4.2.0"

const bound = 2 * time.Minute

// Kafka is one test's broker.
type Kafka struct {
	// Brokers is the KAFKA_BROKERS list of the broker. It stays valid across Stop and Start.
	Brokers   []string
	container *testcontainers.DockerContainer
}

// New starts a broker for the calling test alone and removes it when the test ends. Like the compose
// service, it never creates a topic on its own.
func New(t *testing.T) *Kafka {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	// The advertised address must be known before the start, and stay the same after a restart.
	hostPort := freePort(t)
	address := net.JoinHostPort("127.0.0.1", hostPort)
	container, err := testcontainers.Run(ctx, Image,
		testcontainers.WithEnv(map[string]string{
			"KAFKA_NODE_ID":                          "1",
			"KAFKA_PROCESS_ROLES":                    "broker,controller",
			"KAFKA_LISTENERS":                        "PLAINTEXT://:9092,CONTROLLER://:9093",
			"KAFKA_ADVERTISED_LISTENERS":             "PLAINTEXT://" + address,
			"KAFKA_CONTROLLER_LISTENER_NAMES":        "CONTROLLER",
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":   "CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":         "1@localhost:9093",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR": "1",
			// One partition instead of 50: a fresh broker then has its group coordinator ready in moments.
			"KAFKA_OFFSETS_TOPIC_NUM_PARTITIONS":             "1",
			"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
			"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
			"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS":         "0",
			"KAFKA_AUTO_CREATE_TOPICS_ENABLE":                "false",
		}),
		testcontainers.WithExposedPorts("9092/tcp"),
		testcontainers.WithHostConfigModifier(func(hostConfig *dockercontainer.HostConfig) {
			hostConfig.PortBindings = network.PortMap{network.MustParsePort("9092/tcp"): {{HostPort: hostPort}}}
		}),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("9092/tcp")),
	)
	testcontainers.CleanupContainer(t, container)
	require.NoError(t, err, "the Kafka container did not start")
	k := &Kafka{Brokers: []string{address}, container: container}
	require.NoError(t, k.answers(ctx), "Kafka does not answer")
	return k
}

// Stop shuts the broker down; clients fail to reach it until Start.
func (k *Kafka) Stop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	require.NoError(t, k.container.Stop(ctx, nil), "the Kafka container did not stop")
}

// Start starts the broker again, with its topics and offsets, and returns once it answers.
func (k *Kafka) Start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	require.NoError(t, k.container.Start(ctx), "the Kafka container did not start again")
	require.NoError(t, k.answers(ctx), "Kafka does not answer after a restart")
}

// answers waits until a client can reach the broker.
func (k *Kafka) answers(ctx context.Context) error {
	client, err := kgo.NewClient(kgo.SeedBrokers(k.Brokers...))
	if err != nil {
		return err
	}
	defer client.Close()
	for {
		err := client.Ping(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	return port
}
