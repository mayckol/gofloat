//go:build integration

package testdb_test

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/testdb"
)

var (
	composeService = regexp.MustCompile(`^  ([\w-]+):\s*$`)
	composeImage   = regexp.MustCompile(`^    image:\s*(\S+)\s*$`)
)

func TestComposeRunsTheTestPostgresImage(t *testing.T) {
	compose, err := os.ReadFile("../../docker-compose.yml")
	require.NoError(t, err)
	images := serviceImages(string(compose))

	// seed runs psql from the same image, so it talks to the server with a matching client.
	for _, service := range []string{"postgres", "seed"} {
		assert.Equal(t, testdb.Image, images[service], "image of the %s service in docker-compose.yml", service)
	}
}

// serviceImages maps each compose service to its image line, reading the file line by line: the
// service names sit two spaces in, their keys four.
func serviceImages(compose string) map[string]string {
	images := map[string]string{}
	service := ""
	for _, line := range strings.Split(compose, "\n") {
		if match := composeService.FindStringSubmatch(line); match != nil {
			service = match[1]
			continue
		}
		if match := composeImage.FindStringSubmatch(line); match != nil {
			images[service] = match[1]
		}
	}
	return images
}
