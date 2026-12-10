//go:build integration

package testkafka_test

import (
	"os"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/testkafka"
)

func TestComposeRunsTheTestKafkaImage(t *testing.T) {
	compose, err := os.ReadFile("../../docker-compose.yml")
	require.NoError(t, err)
	service := regexp.MustCompile(`(?m)^  kafka:\n    image:\s*(\S+)$`).FindSubmatch(compose)
	require.NotNil(t, service, "docker-compose.yml has no kafka service with an image line")
	assert.Equal(t, testkafka.Image, string(service[1]))
}
