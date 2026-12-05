package nginx

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

type composeService struct {
	Environment     map[string]string `yaml:"environment"`
	StopGracePeriod string            `yaml:"stop_grace_period"`
	Networks        map[string]struct {
		IPv4Address string `yaml:"ipv4_address"`
	} `yaml:"networks"`
}

type composeFile struct {
	Services map[string]composeService `yaml:"services"`
	Networks map[string]struct {
		IPAM struct {
			Config []struct {
				Subnet  string `yaml:"subnet"`
				IPRange string `yaml:"ip_range"`
			} `yaml:"config"`
		} `yaml:"ipam"`
	} `yaml:"networks"`
}

// loadCompose reads docker-compose.yml, with the shared anchor resolved.
func loadCompose(t *testing.T) composeFile {
	t.Helper()
	src, err := os.ReadFile("../../docker-compose.yml")
	require.NoError(t, err)
	var compose composeFile
	require.NoError(t, yaml.Unmarshal(src, &compose))
	return compose
}

// apiServices returns the api-1 and api-2 services of docker-compose.yml.
func apiServices(t *testing.T) map[string]composeService {
	t.Helper()
	services := loadCompose(t).Services
	apis := map[string]composeService{}
	for _, name := range []string{"api-1", "api-2"} {
		service, found := services[name]
		require.True(t, found, "docker-compose.yml has no %s service", name)
		apis[name] = service
	}
	return apis
}

// composeDrainDelay returns the SHUTDOWN_DRAIN_DELAY that every API service sets. It must be one
// fixed value: a value taken from .env could fall out of step with the nginx config.
func composeDrainDelay(t *testing.T) string {
	t.Helper()
	apis := apiServices(t)
	delay := apis["api-1"].Environment["SHUTDOWN_DRAIN_DELAY"]
	require.NotEmpty(t, delay, "api-1 must set SHUTDOWN_DRAIN_DELAY")
	require.NotContains(t, delay, "${", "SHUTDOWN_DRAIN_DELAY must be fixed, not taken from .env")
	for name, service := range apis {
		require.Equal(t, delay, service.Environment["SHUTDOWN_DRAIN_DELAY"], "%s must set the same SHUTDOWN_DRAIN_DELAY as api-1", name)
	}
	return delay
}
