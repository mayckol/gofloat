package nginx

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// The demo is proxied to the fixed address docker-compose.yml gives it, with no DNS, like the replicas;
// / sends a browser to it.
func TestTheDemoIsServedFromItsFixedComposeAddress(t *testing.T) {
	src, err := os.ReadFile("../../docker-compose.yml")
	require.NoError(t, err)
	var compose struct {
		Services map[string]struct {
			Ports    []string `yaml:"ports"`
			Networks map[string]struct {
				IPv4 string `yaml:"ipv4_address"`
			} `yaml:"networks"`
		} `yaml:"services"`
	}
	require.NoError(t, yaml.Unmarshal(src, &compose))
	demo, found := compose.Services["demo"]
	require.True(t, found, "docker-compose.yml has no demo service")
	assert.Empty(t, demo.Ports, "the demo publishes no host port: nginx is the only way in")

	ds := loadDirectives(t)
	servers := named(inBlock(ds, "upstream demo"), "server")
	require.Len(t, servers, 1)
	assert.Equal(t, []string{demo.Networks["default"].IPv4 + ":8080"}, servers[0].Args)
	assert.Equal(t, []string{"http://demo"}, named(inBlock(ds, "location /demo/"), "proxy_pass")[0].Args)
	assert.Equal(t, []string{"302", "/demo/"}, named(inBlock(ds, "location = /"), "return")[0].Args)
}
