package bus

import (
	"context"
	"strings"
	"testing"

	"github.com/jalocompany/orbit/internal/core/ports"
)

func TestTheBusIsChosenByName(t *testing.T) {
	if _, err := New(Memory); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"", "rabbitmq"} {
		if _, err := New(kind); err == nil || !strings.Contains(err.Error(), "EVENT_BUS") {
			t.Errorf("%q: err = %v", kind, err)
		}
	}
}

func TestMemoryDeliversEverythingUntilClosed(t *testing.T) {
	b, err := New(Memory)
	if err != nil {
		t.Fatal(err)
	}
	received := 0
	b.Subscribe(func(ports.Delivery) { received++ })
	for range 10_000 {
		if err := b.Publish(context.Background(), ports.Delivery{}); err != nil {
			t.Fatal(err)
		}
	}
	if received != 10_000 || b.Health() != nil {
		t.Fatalf("llegaron %d de 10000", received)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if b.Publish(context.Background(), ports.Delivery{}) == nil || b.Health() == nil {
		t.Fatal("cerrado no debe aceptar entregas")
	}
}
