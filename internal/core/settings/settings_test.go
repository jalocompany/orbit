package settings

import (
	"strings"
	"testing"
)

func setenv(t *testing.T, changes map[string]string) {
	t.Helper()
	values := map[string]string{
		"ENVIRONMENT": "staging", "CORE_API_URL": "http://core-api:8080/", "CORE_API_MESSAGES_URL": "http://core-api:8082",
		"MESSAGING_API_KEY": strings.Repeat("a", 32), "ORBIT_API_KEY": strings.Repeat("b", 32),
	}
	for name, value := range changes {
		values[name] = value
	}
	for name, value := range values {
		t.Setenv(name, value)
	}
}

func TestLoad(t *testing.T) {
	setenv(t, nil)
	c, err := Load()
	if err != nil || c.CORE_API_URL != "http://core-api:8080" || c.PORT != 8080 || c.INTERNAL_PORT != 8081 || c.EVENT_BUS != "memory" {
		t.Fatalf("config = %+v, %v", c.PORT, err)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	for name, changes := range map[string]map[string]string{
		"URL sin host":    {"CORE_API_URL": "core-api"},
		"llave corta":     {"ORBIT_API_KEY": "corta"},
		"llaves iguales":  {"ORBIT_API_KEY": strings.Repeat("a", 32)},
		"puertos iguales": {"INTERNAL_PORT": "8080"},
	} {
		t.Run(name, func(t *testing.T) {
			setenv(t, changes)
			_, err := Load()
			if err == nil || strings.Contains(err.Error(), "corta") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
