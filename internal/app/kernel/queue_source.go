package kernel

import "strings"

func QueueSourceFor(key string) string {
	switch {
	case strings.HasPrefix(key, "cli:"):
		return "cli"
	case strings.HasPrefix(key, "web:"):
		return "web"
	case strings.HasPrefix(key, "acp:"):
		return "acp"
	case strings.HasPrefix(key, "api:"):
		return "api"
	case strings.HasPrefix(key, "gw:"):
		return "gateway"
	default:
		return "local"
	}
}
