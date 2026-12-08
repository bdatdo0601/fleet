package nebulanet

import (
	"errors"
	"fmt"
	"net/netip"
	"sync"

	"github.com/slackhq/nebula/overlay"
	"github.com/slackhq/nebula/overlay/tio"
	"github.com/slackhq/nebula/routing"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

const defaultBatchBufSize = 65535

var _ overlay.Device = (*netstackDevice)(nil)

type netstackDevice struct {
	vpnNetworks []netip.Prefix
	localIP     netip.Addr
	tunDev      tun.Device
	net         *netstack.Net

	closeOnce sync.Once
	closeErr  error
}

func newNetstackDevice(vpnNetworks []netip.Prefix, dnsServers []netip.Addr, mtu int) (*netstackDevice, error) {
	if len(vpnNetworks) == 0 {
		return nil, errors.New("nebula config missing overlay network prefix")
	}
	var addrs []netip.Addr
	for _, p := range vpnNetworks {
		addrs = append(addrs, p.Addr())
	}
	if mtu <= 0 {
		mtu = 1300
	}
	tunDev, tnet, err := netstack.CreateNetTUN(addrs, dnsServers, mtu)
	if err != nil {
		return nil, fmt.Errorf("create userspace netstack tun: %w", err)
	}
	return &netstackDevice{
		vpnNetworks: append([]netip.Prefix(nil), vpnNetworks...),
		localIP:     addrs[0],
		tunDev:      tunDev,
		net:         tnet,
	}, nil
}

func (d *netstackDevice) Activate() error {
	return nil
}

func (d *netstackDevice) Networks() []netip.Prefix {
	return d.vpnNetworks
}

func (d *netstackDevice) Name() string {
	return "nebulanet0"
}

func (d *netstackDevice) RoutesFor(ip netip.Addr) routing.Gateways {
	return routing.Gateways{routing.NewGateway(ip, 1)}
}

func (d *netstackDevice) Queues(n int) ([]tio.Queue, error) {
	if n <= 0 {
		return nil, fmt.Errorf("invalid queue count %d", n)
	}
	return []tio.Queue{tio.NewSingleQueueNoClose(d, defaultBatchBufSize)}, nil
}

func (d *netstackDevice) Read(p []byte) (int, error) {
	bufs := [][]byte{p}
	sizes := []int{0}
	n, err := d.tunDev.Read(bufs, sizes, 0)
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, nil
	}
	return sizes[0], nil
}

func (d *netstackDevice) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if _, err := d.tunDev.Write([][]byte{p}, 0); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (d *netstackDevice) Close() error {
	d.closeOnce.Do(func() {
		d.closeErr = d.tunDev.Close()
	})
	return d.closeErr
}

func (d *netstackDevice) Net() *netstack.Net {
	return d.net
}
