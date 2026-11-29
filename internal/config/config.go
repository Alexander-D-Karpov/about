package config

import (
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Port              string
	DataPath          string
	StaticPath        string
	MediaPath         string
	AdminUser         string
	AdminPass         string
	LastFMKey         string
	KoitoURL          string
	HCGatewayURL      string
	HCGatewayUser     string
	HCGatewayPassword string
	SteamKey          string
	// ServicesProxyURL routes the service-status checker through a proxy so the
	// checks egress from wherever the proxy runs. The about page is hosted on an
	// edge server that cannot reach the self-hosted services directly; pointing
	// this at a proxy inside their network lets the checks resolve and connect.
	// Accepts http://, https://, socks5:// or socks5h:// (all handled natively
	// by http.Transport.Proxy). Empty means check directly, as before.
	ServicesProxyURL string
	Debug            bool
	// Prometheus Push (Sending data)
	PrometheusPushGateway  string
	PrometheusUser         string
	PrometheusPassword     string
	PrometheusJobName      string
	PrometheusPushInterval int
	// Prometheus Query (Reading data for stats page)
	PrometheusQueryURL string
	// Spotify
	SpotifyClientID     string
	SpotifyClientSecret string
	SpotifyRefreshToken string
}

func Load() *Config {
	return &Config{
		Port:              getEnv("PORT", "8080"),
		DataPath:          getEnv("DATA_PATH", "./data"),
		StaticPath:        getEnv("STATIC_PATH", "./static"),
		MediaPath:         getEnv("MEDIA_PATH", "./media"),
		AdminUser:         getEnv("ADMIN_USER", "admin"),
		AdminPass:         getEnv("ADMIN_PASS", "password"),
		LastFMKey:         getEnv("LASTFM_API_KEY", ""),
		KoitoURL:          strings.TrimRight(getEnv("KOITO_URL", ""), "/"),
		SteamKey:          getEnv("STEAM_API_KEY", ""),
		ServicesProxyURL:  strings.TrimSpace(getEnv("SERVICES_PROXY_URL", "")),
		HCGatewayURL:      getEnv("HCGATEWAY_URL", "https://api.hcgateway.shuchir.dev"),
		HCGatewayUser:     getEnv("HCGATEWAY_USER", ""),
		HCGatewayPassword: getEnv("HCGATEWAY_PASSWORD", ""),
		Debug:             getEnvBool("DEBUG", false),

		PrometheusPushGateway:  strings.TrimRight(getEnv("PROMETHEUS_PUSHGATEWAY_URL", ""), "/"),
		PrometheusUser:         getEnv("PROMETHEUS_USER", ""),
		PrometheusPassword:     getEnv("PROMETHEUS_PASSWORD", ""),
		PrometheusJobName:      getEnv("PROMETHEUS_JOB_NAME", "about_page"),
		PrometheusPushInterval: getEnvInt("PROMETHEUS_PUSH_INTERVAL", 15),

		PrometheusQueryURL: strings.TrimRight(getEnv("PROMETHEUS_QUERY_URL", ""), "/"),

		SpotifyClientID:     getEnv("SPOTIFY_CLIENT_ID", ""),
		SpotifyClientSecret: getEnv("SPOTIFY_CLIENT_SECRET", ""),
		SpotifyRefreshToken: getEnv("SPOTIFY_REFRESH_TOKEN", ""),
	}
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func getEnvBool(key string, defaultValue bool) bool {
	if value := os.Getenv(key); value != "" {
		if parsed, err := strconv.ParseBool(value); err == nil {
			return parsed
		}
	}
	return defaultValue
}

func getEnvInt(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil {
			return parsed
		}
	}
	return defaultValue
}
