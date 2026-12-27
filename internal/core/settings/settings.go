// Package settings lee la configuración del entorno.
package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strings"

	"github.com/joho/godotenv"
	"github.com/kelseyhightower/envconfig"
)

// minKey es lo mínimo de una llave entre servicios.
const minKey = 32

// Config son las variables de Orbit.
type Config struct {
	ENVIRONMENT string `default:"local"`
	// PORT es el de la app y /health. INTERNAL_PORT es el que llama core-api: no se publica.
	PORT          int    `default:"8080"`
	INTERNAL_PORT int    `default:"8081"`
	LOG_LEVEL     string `default:"info"`

	// CORE_API_URL es la dirección normal de core-api, para leer sus llaves públicas.
	CORE_API_URL string `required:"true"`
	// CORE_API_MESSAGES_URL es la de su puerto de mensajes (MESSAGING_PORT).
	CORE_API_MESSAGES_URL string `required:"true"`
	// MESSAGING_API_KEY es la llave con la que Orbit llama a core-api. Allá se llama igual.
	MESSAGING_API_KEY string `required:"true"`
	// ORBIT_API_KEY es la llave con la que core-api llama a Orbit. Allá se llama igual.
	ORBIT_API_KEY string `required:"true"`

	// JWT_ISSUER y JWT_AUDIENCE deben valer lo mismo que en core-api.
	JWT_ISSUER   string `default:"jalo-api"`
	JWT_AUDIENCE string `default:"jalo-api"`

	// EVENT_BUS elige cómo se reparten las entregas. Solo hay "memory", para una instancia.
	EVENT_BUS string `default:"memory"`
}

// Load lee .envs/.env.<ambiente>, si existe, y el entorno, que siempre gana.
func Load() (Config, error) {
	environment := os.Getenv("ENVIRONMENT")
	if environment == "" {
		environment = "local"
	}
	if err := godotenv.Load(".envs/.env." + environment); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Config{}, errors.New("the .env file is not valid") // Sin el detalle: repite la línea.
	}
	var c Config
	if err := envconfig.Process("", &c); err != nil {
		return Config{}, err
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	for name, value := range map[string]*string{"CORE_API_URL": &c.CORE_API_URL, "CORE_API_MESSAGES_URL": &c.CORE_API_MESSAGES_URL} {
		u, err := url.Parse(*value)
		if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("%s must be an http or https URL", name)
		}
		*value = strings.TrimRight(*value, "/")
	}
	for name, value := range map[string]string{"MESSAGING_API_KEY": c.MESSAGING_API_KEY, "ORBIT_API_KEY": c.ORBIT_API_KEY} {
		if len(value) < minKey {
			return fmt.Errorf("%s must have at least %d characters", name, minKey)
		}
	}
	if c.MESSAGING_API_KEY == c.ORBIT_API_KEY {
		return errors.New("MESSAGING_API_KEY and ORBIT_API_KEY must be different")
	}
	if c.PORT == c.INTERNAL_PORT {
		return errors.New("PORT and INTERNAL_PORT must be different")
	}
	return nil
}
