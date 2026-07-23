package serverconfig

import (
	"fmt"
	"os"
	"strings"
)

// Secret reads a server secret from NAME or NAME_FILE. The file form is
// intended for Docker/Swarm/Kubernetes secret mounts and avoids placing the
// secret value in the container environment.
func Secret(name string) (string, error) {
	value := strings.TrimSpace(os.Getenv(name))
	file := strings.TrimSpace(os.Getenv(name + "_FILE"))
	if value != "" && file != "" {
		return "", fmt.Errorf("%s and %s_FILE must not both be set", name, name)
	}
	if file == "" {
		return value, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read %s_FILE: %w", name, err)
	}
	value = strings.TrimSpace(string(data))
	if value == "" {
		return "", fmt.Errorf("%s_FILE points to an empty secret", name)
	}
	return value, nil
}
