// Package documentaclprobe is an assembly experiment, not an ACL implementation.
package documentaclprobe

type Provider struct{}

func NewProvider() *Provider  { return &Provider{} }
func (*Provider) Ready() bool { return true }
