package documentaclprobe

import (
	"go.uber.org/dig"
	"testing"
)

func TestProviderIsInjected(t *testing.T) {
	c := dig.New()
	if err := c.Provide(NewProvider); err != nil {
		t.Fatal(err)
	}
	if err := c.Invoke(func(p *Provider) {
		if !p.Ready() {
			t.Fatal("W00 provider not ready")
		}
	}); err != nil {
		t.Fatal(err)
	}
}
