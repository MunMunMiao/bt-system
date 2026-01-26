package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

type Config struct {
	HTTPAddr               string
	DatabaseURL            string
	NatsURL                string
	AgentRegistrationToken string
	LogLevel               string
	LogFormat              string
	AgentRegisterHost      string
	AgentRegisterKey       string
	AgentName              string
	AgentHeartbeat         time.Duration
	AgentDHTAddr           string
	AgentPublicIP          string
	AgentDHTCachePath      string
	AgentDHTExtraAddrs     string
	AgentBTListenAddr      string
	NatsConfigured         bool
	DatabaseConfigured     bool
}

func Load(service string, flags *pflag.FlagSet) Config {
	v := viper.New()
	v.SetConfigType("yaml")

	cfgFile := ""
	if flags != nil {
		if flag := flags.Lookup("config"); flag != nil && flag.Changed {
			cfgFile = strings.TrimSpace(flag.Value.String())
		}
	}
	if cfgFile == "" {
		cfgFile = strings.TrimSpace(os.Getenv("CONFIG_FILE"))
	}
	if cfgFile != "" {
		v.SetConfigFile(cfgFile)
	} else {
		v.SetConfigName("config")
		v.AddConfigPath(".")
		v.AddConfigPath(filepath.Join(os.Getenv("HOME"), ".bt-system"))
	}
	if err := v.ReadInConfig(); err != nil && cfgFile != "" {
		slog.Warn("config file load failed", "err", err, "path", cfgFile)
	}

	defaults := map[string]string{
		"HTTP_ADDR":           ":8080",
		"DATABASE_URL":        "postgres://postgres:secret@localhost:5432/bt_index?sslmode=disable",
		"NATS_URL":            "nats://127.0.0.1:4222",
		"LOG_LEVEL":           "warn",
		"LOG_FORMAT":          "text",
		"AGENT_REGISTER_HOST": "http://localhost:8080",
	}

	return Config{
		HTTPAddr:               resolveString(v, flags, service, "http_addr", defaults["HTTP_ADDR"], "http-addr", "HTTP_ADDR"),
		DatabaseURL:            resolveString(v, flags, service, "database_url", defaults["DATABASE_URL"], "database-url", "DATABASE_URL"),
		NatsURL:                resolveString(v, flags, service, "nats_url", defaults["NATS_URL"], "nats-url", "NATS_URL"),
		AgentRegistrationToken: resolveString(v, flags, service, "agent_registration_token", "", "agent-registration-token", "BT_AGENT_REGISTRATION_TOKEN"),
		LogLevel:               resolveString(v, flags, service, "log_level", defaults["LOG_LEVEL"], "log-level", "LOG_LEVEL"),
		LogFormat:              resolveString(v, flags, service, "log_format", defaults["LOG_FORMAT"], "log-format", "LOG_FORMAT"),
		AgentRegisterHost:      resolveString(v, flags, service, "register.host", defaults["AGENT_REGISTER_HOST"], "host", "BT_AGENT_REGISTER_HOST"),
		AgentRegisterKey:       resolveString(v, flags, service, "register.key", "", "key", "BT_AGENT_REGISTER_KEY"),
		AgentName:              resolveString(v, flags, service, "name", "", "name", "BT_AGENT_NAME"),
		AgentHeartbeat:         resolveDuration(v, flags, service, "heartbeat", 0, "heartbeat", "BT_AGENT_HEARTBEAT"),
		AgentDHTAddr:           resolveString(v, flags, service, "dht_addr", "", "dht-addr", "BT_AGENT_DHT_ADDR"),
		AgentPublicIP:          resolveString(v, flags, service, "public_ip", "", "public-ip", "BT_AGENT_PUBLIC_IP"),
		AgentDHTCachePath:      resolveString(v, flags, service, "dht_cache_path", "", "dht-cache", "BT_AGENT_DHT_CACHE_PATH"),
		AgentDHTExtraAddrs:     resolveString(v, flags, service, "dht_extra_addrs", "", "dht-extra-addr", "BT_AGENT_DHT_EXTRA_ADDRS"),
		AgentBTListenAddr:      resolveString(v, flags, service, "bt_listen_addr", "", "bt-listen", "BT_AGENT_BT_LISTEN_ADDR"),
		NatsConfigured:         isExplicitlyConfigured(v, flags, service, "nats_url", "nats-url", "NATS_URL"),
		DatabaseConfigured:     isExplicitlyConfigured(v, flags, service, "database_url", "database-url", "DATABASE_URL"),
	}
}

func resolveString(v *viper.Viper, flags *pflag.FlagSet, service, key, fallback, flagName string, envKeys ...string) string {
	if val, ok := flagString(flags, flagName); ok && val != "" {
		return val
	}
	if val, ok := envString(envKeys...); ok {
		return val
	}
	if val := getString(v, service, key); val != "" {
		return val
	}
	return fallback
}

func resolveDuration(v *viper.Viper, flags *pflag.FlagSet, service, key string, fallback time.Duration, flagName string, envKeys ...string) time.Duration {
	if val, ok := flagString(flags, flagName); ok && val != "" {
		if parsed, err := time.ParseDuration(val); err == nil {
			return parsed
		} else {
			slog.Warn("invalid duration flag", "flag", flagName, "value", val, "err", err)
		}
	}
	if val, ok := envString(envKeys...); ok {
		if parsed, err := time.ParseDuration(val); err == nil {
			return parsed
		} else {
			slog.Warn("invalid duration env", "keys", strings.Join(envKeys, ","), "value", val, "err", err)
		}
	}
	if val := getDuration(v, service, key); val > 0 {
		return val
	}
	return fallback
}

func getString(v *viper.Viper, service, key string) string {
	if service != "" {
		if val := strings.TrimSpace(v.GetString(service + "." + key)); val != "" {
			return val
		}
	}
	if val := strings.TrimSpace(v.GetString("common." + key)); val != "" {
		return val
	}
	return ""
}

func getDuration(v *viper.Viper, service, key string) time.Duration {
	if service != "" {
		if val := strings.TrimSpace(v.GetString(service + "." + key)); val != "" {
			if parsed, err := time.ParseDuration(val); err == nil {
				return parsed
			} else {
				slog.Warn("invalid duration config", "key", service+"."+key, "value", val, "err", err)
			}
		}
	}
	if val := strings.TrimSpace(v.GetString("common." + key)); val != "" {
		if parsed, err := time.ParseDuration(val); err == nil {
			return parsed
		} else {
			slog.Warn("invalid duration config", "key", "common."+key, "value", val, "err", err)
		}
	}
	return 0
}

func isExplicitlyConfigured(v *viper.Viper, flags *pflag.FlagSet, service, key, flagName string, envKeys ...string) bool {
	if val, ok := flagString(flags, flagName); ok && val != "" {
		return true
	}
	if _, ok := envString(envKeys...); ok {
		return true
	}
	if val := getString(v, service, key); val != "" {
		return true
	}
	return false
}

func flagString(flags *pflag.FlagSet, name string) (string, bool) {
	if flags == nil || name == "" {
		return "", false
	}
	flag := flags.Lookup(name)
	if flag == nil || !flag.Changed {
		return "", false
	}
	return strings.TrimSpace(flag.Value.String()), true
}

func envString(keys ...string) (string, bool) {
	for _, key := range keys {
		if key == "" {
			continue
		}
		if val, ok := os.LookupEnv(key); ok && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val), true
		}
	}
	return "", false
}
