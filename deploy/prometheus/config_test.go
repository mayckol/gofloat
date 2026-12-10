package prometheus

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// service holds the docker-compose.yml fields these tests read. The replicas get theirs from
// the x-api anchor through the merge key.
type service struct {
	Image       string            `yaml:"image"`
	Profiles    []string          `yaml:"profiles"`
	Ports       []string          `yaml:"ports"`
	Environment map[string]string `yaml:"environment"`
	Volumes     []string          `yaml:"volumes"`
}

var (
	replicas    = []string{"api-1", "api-2"}
	obsServices = []string{"jaeger", "prometheus", "grafana"}
)

func loadYAML(t *testing.T, path string, out any) {
	t.Helper()
	src, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(src, out), path)
}

func loadServices(t *testing.T) map[string]service {
	t.Helper()
	var compose struct {
		Services map[string]service `yaml:"services"`
	}
	loadYAML(t, "../../docker-compose.yml", &compose)
	for _, name := range slices.Concat(replicas, obsServices) {
		require.Contains(t, compose.Services, name, "docker-compose.yml has no %s service", name)
	}
	return compose.Services
}

// publishedPorts returns the host and container ports of a short-syntax ports entry, without its
// host address and protocol: "127.0.0.1:9090:9090/tcp" gives [9090 9090].
func publishedPorts(entry string) []string {
	parts := strings.Split(strings.Split(entry, "/")[0], ":")
	if len(parts) == 3 {
		parts = parts[1:]
	}
	return parts
}

func TestPrometheusScrapesEachReplicaAndTheWorkerOnItsMetricsPortEvery5s(t *testing.T) {
	services := loadServices(t)
	var want []string
	for _, name := range append(slices.Clone(replicas), "worker") {
		port := services[name].Environment["METRICS_PORT"]
		require.NotEmpty(t, port, "%s fixes no METRICS_PORT", name)
		want = append(want, name+":"+port)
	}

	var config struct {
		Global struct {
			ScrapeInterval string `yaml:"scrape_interval"`
		} `yaml:"global"`
		ScrapeConfigs []struct {
			JobName        string `yaml:"job_name"`
			ScrapeInterval string `yaml:"scrape_interval"`
			StaticConfigs  []struct {
				Targets []string `yaml:"targets"`
			} `yaml:"static_configs"`
		} `yaml:"scrape_configs"`
	}
	loadYAML(t, "prometheus.yml", &config)

	var targets []string
	for _, job := range config.ScrapeConfigs {
		interval := job.ScrapeInterval
		if interval == "" {
			interval = config.Global.ScrapeInterval
		}
		assert.Equal(t, "5s", interval, "scrape interval of job %s", job.JobName)
		for _, static := range job.StaticConfigs {
			targets = append(targets, static.Targets...)
		}
	}
	assert.ElementsMatch(t, want, targets, "prometheus.yml targets against each service's METRICS_PORT")
}

func TestNoServicePublishesTheMetricsOrOTLPPorts(t *testing.T) {
	services := loadServices(t)
	internal := []string{services["api-1"].Environment["METRICS_PORT"], "4317", "4318"}
	for name, svc := range services {
		for _, entry := range svc.Ports {
			for _, port := range internal {
				assert.NotContains(t, publishedPorts(entry), port, "service %s publishes %q", name, entry)
			}
		}
	}
}

func TestObsServicesRunOnlyInTheObsProfileOnLoopbackPorts(t *testing.T) {
	services := loadServices(t)
	for _, name := range obsServices {
		svc := services[name]
		assert.Equal(t, []string{"obs"}, svc.Profiles, "profiles of %s", name)
		assert.Regexp(t, `:v?\d+\.\d+\.\d+$`, svc.Image, "image of %s is not pinned to an exact version", name)
		assert.NotEmpty(t, svc.Ports, "%s publishes no web page", name)
		for _, entry := range svc.Ports {
			assert.True(t, strings.HasPrefix(entry, "127.0.0.1:"), "service %s publishes %q beyond loopback", name, entry)
		}
	}
}

func TestReplicasSendSpansToTheJaegerService(t *testing.T) {
	services := loadServices(t)
	for _, name := range replicas {
		assert.Equal(t, "http://jaeger:4318", services[name].Environment["OTEL_EXPORTER_OTLP_ENDPOINT"], "endpoint of %s", name)
	}
}

func TestGrafanaLoadsDashboardsFromTheMountedFolder(t *testing.T) {
	services := loadServices(t)
	var mountTarget string
	for _, volume := range services["grafana"].Volumes {
		parts := strings.Split(volume, ":")
		if parts[0] == "./deploy/grafana/dashboards" {
			mountTarget = parts[1]
		}
	}
	require.NotEmpty(t, mountTarget, "grafana does not mount ./deploy/grafana/dashboards")

	var provisioning struct {
		Providers []struct {
			Options struct {
				Path string `yaml:"path"`
			} `yaml:"options"`
		} `yaml:"providers"`
	}
	loadYAML(t, "../grafana/provisioning/dashboards/dashboards.yml", &provisioning)
	require.Len(t, provisioning.Providers, 1)
	assert.Equal(t, mountTarget, provisioning.Providers[0].Options.Path, "dashboard provider path against the grafana mount")
}
