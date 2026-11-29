//go:build !windows

package tray

// impl is empty on platforms without a Windows notification area.
type impl struct{}

func start(Options) (*impl, error) { return nil, nil }

func (*impl) stop()                 {}
func (*impl) notify(string, string) {}
