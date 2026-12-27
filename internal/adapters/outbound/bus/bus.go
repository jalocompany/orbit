// Package bus tiene los buses que se pueden elegir con EVENT_BUS.
package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jalocompany/orbit/internal/core/ports"
)

// Memory es el único bus por ahora: entrega dentro del mismo proceso, así que solo sirve con
// una instancia de Orbit.
const Memory = "memory"

// New crea el bus elegido. Para tener varias instancias hace falta agregar aquí uno
// compartido, por ejemplo RabbitMQ con una cola por instancia.
func New(kind string) (ports.Bus, error) {
	if kind != Memory {
		return nil, fmt.Errorf("EVENT_BUS=%q is not supported: use %q", kind, Memory)
	}
	return &memory{}, nil
}

var errClosed = errors.New("the bus is closed")

// memory entrega en la misma llamada: no hay cola que se llene ni nada que perder.
type memory struct {
	mu          sync.RWMutex
	closed      bool
	subscribers []func(ports.Delivery)
}

func (m *memory) Publish(_ context.Context, delivery ports.Delivery) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return errClosed
	}
	for _, deliver := range m.subscribers {
		deliver(delivery)
	}
	return nil
}

func (m *memory) Subscribe(deliver func(ports.Delivery)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subscribers = append(m.subscribers, deliver)
}

func (m *memory) Health() error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return errClosed
	}
	return nil
}

func (m *memory) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}
