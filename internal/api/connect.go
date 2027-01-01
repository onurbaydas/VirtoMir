package api

// Connections: private networks between servers, devices let into them, tunnels to
// firewalls of others, published sites and tunnels from servers behind NAT (internal/connect). All of it is root's work on servers, so
// all of it, reading too, is for admins.

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/skip2/go-qrcode" // MIT

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/connect"
	"github.com/onurbaydas/virtomir/internal/virt"
)

type connectAPI struct {
	s *Server
	m *connect.Manager
}

// newConnectAPI opens the connections of file; empty: they live in memory.
func newConnectAPI(s *Server, file string, log *slog.Logger) *connectAPI {
	a := &connectAPI{s: s}
	m, err := connect.Open(file, connect.Options{Servers: a, Hash: virt.HashForRequests, MachineAddress: a.machineAddress, Log: log})
	if err != nil && log != nil {
		log.Error("connections", "err", err)
	}
	a.m = m
	return a
}

// Run does what goes on by itself until ctx ends: devices expire, proxies follow machines.
func (a *connectAPI) Run(ctx context.Context) {
	if !a.s.servers.off {
		a.m.Run(ctx)
	}
}

func (a *connectAPI) Host(id string) (admin.Host, error) { return a.s.serverByID(id) }
func (a *connectAPI) Name(id string) string              { return a.s.serverName(id) }

// machineAddress is a machine's own address, IPv4 where it has one.
func (a *connectAPI) machineAddress(uuid string) (string, error) {
	d, err := a.s.backend.DomainDetail(uuid)
	if err != nil {
		return "", err
	}
	six := ""
	for _, x := range d.Devices {
		for _, s := range x.Addresses {
			host, _, _ := strings.Cut(s, "/")
			ip, err := netip.ParseAddr(host)
			switch {
			case err != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast():
			case ip.Is4():
				return host, nil
			case six == "":
				six = host
			}
		}
	}
	if six == "" {
		return "", admin.Refusedf("the machine shows no address")
	}
	return six, nil
}

func (a *connectAPI) routes(mux *routeMux) {
	for pattern, h := range map[string]http.HandlerFunc{
		"GET /api/v1/connections":                                              a.listConnections,
		"GET /api/v1/connections/servers/{server}":                             a.lookAtConnectionServer,
		"POST /api/v1/connections/networks":                                    a.createPrivateNetwork,
		"DELETE /api/v1/connections/networks/{network}":                        a.deletePrivateNetwork,
		"GET /api/v1/connections/networks/{network}/health":                    a.privateNetworkHealth,
		"PUT /api/v1/connections/networks/{network}/members":                   a.putPrivateNetworkMember,
		"DELETE /api/v1/connections/networks/{network}/members/{server}":       a.removePrivateNetworkMember,
		"POST /api/v1/connections/networks/{network}/members/{server}/new-key": a.rotatePrivateNetworkKey,
		"POST /api/v1/connections/networks/{network}/devices":                  a.addPrivateNetworkDevice,
		"DELETE /api/v1/connections/networks/{network}/devices/{device}":       a.removePrivateNetworkDevice,
		"PUT /api/v1/connections/proxies":                                      a.putWebProxy,
		"POST /api/v1/connections/proxies/preview":                             a.previewWebProxy,
		"POST /api/v1/connections/proxies/{proxy}/test":                        a.testWebProxy,
		"GET /api/v1/connections/proxies/{proxy}/caught":                       a.caughtByWebProxy,
		"DELETE /api/v1/connections/proxies/{proxy}":                           a.deleteWebProxy,
		"POST /api/v1/connections/tunnels":                                     a.createReverseTunnel,
		"GET /api/v1/connections/tunnels/{tunnel}":                             a.reverseTunnelState,
		"DELETE /api/v1/connections/tunnels/{tunnel}":                          a.deleteReverseTunnel,
		"PUT /api/v1/connections/gateways":                                     a.putIPsecTunnel,
		"GET /api/v1/connections/gateways/{gateway}":                           a.ipsecTunnelState,
		"POST /api/v1/connections/gateways/{gateway}/test":                     a.testIPsecTunnel,
		"GET /api/v1/connections/gateways/{gateway}/other-side":                a.ipsecTunnelOtherSide,
		"DELETE /api/v1/connections/gateways/{gateway}":                        a.deleteIPsecTunnel,
		"PUT /api/v1/connections/tailnets":                                     a.putServerInTailnet,
		"GET /api/v1/connections/tailnets/{server}":                            a.tailnetState,
		"DELETE /api/v1/connections/tailnets/{server}":                         a.takeServerOutOfTailnet,
		"PUT /api/v1/connections/exits":                                        a.putWayOut,
		"GET /api/v1/connections/exits/{server}":                               a.wayOutState,
		"DELETE /api/v1/connections/exits/{server}":                            a.deleteWayOut,
		"PUT /api/v1/connections/services":                                     a.putSharedService,
		"GET /api/v1/connections/services/{server}":                            a.sharedServicesState,
		"DELETE /api/v1/connections/services/{service}":                        a.deleteSharedService,
	} {
		mux.named(pattern, handlerName(h), a.adminsOnly(h))
	}
}

// adminsOnly stands before every handler, whatever requiredRole says of the path.
func (a *connectAPI) adminsOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch who := identity(r); {
		case who.Role < auth.Admin || who.Scope != nil:
			a.s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "Connections between servers are for administrators."})
		case a.s.servers.off:
			_, err := a.s.serverByID("host")
			a.s.writeError(w, err)
		default:
			h(w, r)
		}
	}
}

// job does work that takes long; its output are the job's messages, the last one its result.
func (a *connectAPI) job(w http.ResponseWriter, title string, work func(context.Context, *lastLine) error) {
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("connections", title, func(ctx context.Context, report func(string)) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		defer cancel()
		l := &lastLine{}
		l.lines.report = func(t string) { l.last = t; report(t) }
		err := work(ctx, l)
		return l.last, err
	}))
}

type lastLine struct {
	lines reportLines
	last  string
}

func (l *lastLine) Write(p []byte) (int, error) { return l.lines.Write(p) }

// answer runs what is over soon.
func (a *connectAPI) answer(w http.ResponseWriter, r *http.Request, f func(context.Context) (any, error)) {
	ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
	defer cancel()
	v, err := f(ctx)
	switch {
	case err != nil:
		a.s.writeError(w, err)
	case v == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		a.s.writeJSON(w, http.StatusOK, v)
	}
}

func (a *connectAPI) listConnections(w http.ResponseWriter, _ *http.Request) {
	st := a.m.State()
	for i := range st.Proxies {
		st.Proxies[i] = st.Proxies[i].Public()
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"networks": st.Networks, "proxies": st.Proxies, "tunnels": st.Tunnels, "gateways": st.Gateways, "tailnets": st.Tailnets, "services": st.Services, "exits": st.Exits})
}

func (a *connectAPI) lookAtConnectionServer(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.Look(ctx, r.PathValue("server")) })
}

func (a *connectAPI) createPrivateNetwork(w http.ResponseWriter, r *http.Request) {
	var b connect.NewNetwork
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := b.Check(); err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, b.Name)
	a.job(w, "Private network "+b.Name, func(ctx context.Context, l *lastLine) error {
		_, err := a.m.CreateNetwork(ctx, b, l)
		return err
	})
}

func force(r *http.Request) bool { return r.URL.Query().Get("force") == "true" }

func (a *connectAPI) deletePrivateNetwork(w http.ResponseWriter, r *http.Request) {
	id, f := r.PathValue("network"), force(r)
	a.job(w, "Delete a private network", func(ctx context.Context, l *lastLine) error { return a.m.DeleteNetwork(ctx, id, f, l) })
}

func (a *connectAPI) privateNetworkHealth(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.Health(ctx, r.PathValue("network")) })
}

func (a *connectAPI) putPrivateNetworkMember(w http.ResponseWriter, r *http.Request) {
	var b connect.NewMember
	if !a.s.decode(w, r, &b) {
		return
	}
	id, name := r.PathValue("network"), a.s.serverName(b.Server)
	noteDetail(r, name)
	a.job(w, name+" in a private network", func(ctx context.Context, l *lastLine) error { return a.m.AddMember(ctx, id, b, l) })
}

func (a *connectAPI) removePrivateNetworkMember(w http.ResponseWriter, r *http.Request) {
	id, server, f := r.PathValue("network"), r.PathValue("server"), force(r)
	name := a.s.serverName(server)
	noteDetail(r, name)
	a.job(w, "Take "+name+" out of a private network", func(ctx context.Context, l *lastLine) error { return a.m.RemoveMember(ctx, id, server, f, l) })
}

func (a *connectAPI) rotatePrivateNetworkKey(w http.ResponseWriter, r *http.Request) {
	id, server, f := r.PathValue("network"), r.PathValue("server"), force(r)
	name := a.s.serverName(server)
	noteDetail(r, name)
	a.job(w, "New key for "+name, func(ctx context.Context, l *lastLine) error { return a.m.RotateKey(ctx, id, server, f, l) })
}

// connectProfile is a device's way in. Its key is in this answer and nowhere else.
type connectProfile struct {
	Device connect.Device `json:"device"`
	Text   string         `json:"text"`
	// QR is the text as a picture that WireGuard's app reads.
	QR string `json:"qr"`
}

func (a *connectAPI) addPrivateNetworkDevice(w http.ResponseWriter, r *http.Request) {
	var b connect.NewDevice
	if !a.s.decode(w, r, &b) {
		return
	}
	noteDetail(r, b.Name)
	w.Header().Set("Cache-Control", "no-store")
	a.answer(w, r, func(ctx context.Context) (any, error) {
		d, text, err := a.m.AddDevice(ctx, r.PathValue("network"), b)
		if err != nil {
			return nil, err
		}
		// Low correction: a screen has no scratches, and larger squares are easier to read.
		png, err := qrcode.Encode(text, qrcode.Low, 512)
		if err != nil {
			return nil, err
		}
		return connectProfile{Device: d, Text: text, QR: "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)}, nil
	})
}

func (a *connectAPI) removePrivateNetworkDevice(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) {
		return nil, a.m.RemoveDevice(ctx, r.PathValue("network"), r.PathValue("device"))
	})
}

func (a *connectAPI) putWebProxy(w http.ResponseWriter, r *http.Request) {
	var b connect.Proxy
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := b.Check(); err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, strings.Join(b.Domains, " ")+" on "+a.s.serverName(b.Server))
	f := force(r)
	a.job(w, "Publish "+b.Domains[0], func(ctx context.Context, l *lastLine) error {
		_, err := a.m.SaveProxy(ctx, b, f, l)
		return err
	})
}

func (a *connectAPI) previewWebProxy(w http.ResponseWriter, r *http.Request) {
	var b connect.Proxy
	if !a.s.decode(w, r, &b) {
		return
	}
	a.answer(w, r, func(context.Context) (any, error) {
		text, err := a.m.PreviewProxy(b)
		return textBody{text}, err
	})
}

func (a *connectAPI) testWebProxy(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.TestProxy(ctx, r.PathValue("proxy")) })
}

func (a *connectAPI) caughtByWebProxy(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.CaughtBy(ctx, r.PathValue("proxy")) })
}

func (a *connectAPI) deleteWebProxy(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) {
		return nil, a.m.DeleteProxy(ctx, r.PathValue("proxy"), force(r))
	})
}

// connectTunnel is a new tunnel with the script for the server behind NAT, shown once.
type connectTunnel struct {
	Tunnel connect.Tunnel `json:"tunnel"`
	Script string         `json:"script"`
}

func (a *connectAPI) createReverseTunnel(w http.ResponseWriter, r *http.Request) {
	var b connect.NewTunnel
	if !a.s.decode(w, r, &b) {
		return
	}
	noteDetail(r, b.Name+" through "+a.s.serverName(b.Relay))
	w.Header().Set("Cache-Control", "no-store")
	a.answer(w, r, func(ctx context.Context) (any, error) {
		mine, err := a.s.hostSetup.PublicKey(ctx, "virtomir")
		if err != nil {
			return nil, err
		}
		t, script, err := a.m.CreateTunnel(ctx, b, mine)
		if err != nil {
			return nil, err
		}
		return connectTunnel{t, script}, nil
	})
}

type connectTunnelState struct {
	Up bool `json:"up"`
}

func (a *connectAPI) reverseTunnelState(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) {
		up, err := a.m.TunnelUp(ctx, r.PathValue("tunnel"))
		return connectTunnelState{up}, err
	})
}

func (a *connectAPI) deleteReverseTunnel(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return nil, a.m.DeleteTunnel(ctx, r.PathValue("tunnel")) })
}

func (a *connectAPI) putIPsecTunnel(w http.ResponseWriter, r *http.Request) {
	var b connect.NewGateway
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := b.Check(); err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, b.Name+" on "+a.s.serverName(b.Server))
	a.job(w, "Tunnel "+b.Name, func(ctx context.Context, l *lastLine) error {
		_, err := a.m.SaveGateway(ctx, b, l)
		return err
	})
}

func (a *connectAPI) ipsecTunnelState(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.GatewayUp(ctx, r.PathValue("gateway"), false) })
}

func (a *connectAPI) testIPsecTunnel(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.GatewayUp(ctx, r.PathValue("gateway"), true) })
}

func (a *connectAPI) ipsecTunnelOtherSide(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store") // the shared key is in it
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.GatewayOtherSide(ctx, r.PathValue("gateway")) })
}

func (a *connectAPI) deleteIPsecTunnel(w http.ResponseWriter, r *http.Request) {
	id, f := r.PathValue("gateway"), force(r)
	a.job(w, "Delete a tunnel", func(ctx context.Context, l *lastLine) error { return a.m.DeleteGateway(ctx, id, f, l) })
}

func (a *connectAPI) putWayOut(w http.ResponseWriter, r *http.Request) {
	var b connect.NewExit
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := b.Check(); err != nil {
		a.s.writeError(w, err)
		return
	}
	name := a.s.serverName(b.Server)
	noteDetail(r, name)
	a.job(w, "A way out through "+name, func(ctx context.Context, l *lastLine) error { return a.m.SaveExit(ctx, b, l) })
}

func (a *connectAPI) wayOutState(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.ExitUp(ctx, r.PathValue("server")) })
}

func (a *connectAPI) deleteWayOut(w http.ResponseWriter, r *http.Request) {
	server, f := r.PathValue("server"), force(r)
	name := a.s.serverName(server)
	noteDetail(r, name)
	a.job(w, "No way out through "+name+" any more", func(ctx context.Context, l *lastLine) error { return a.m.DeleteExit(ctx, server, f, l) })
}

func (a *connectAPI) putServerInTailnet(w http.ResponseWriter, r *http.Request) {
	var b connect.NewTailnet
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := b.Check(); err != nil {
		a.s.writeError(w, err)
		return
	}
	name := a.s.serverName(b.Server)
	noteDetail(r, name)
	a.job(w, name+" in a tailnet", func(ctx context.Context, l *lastLine) error { return a.m.SaveTailnet(ctx, b, l) })
}

func (a *connectAPI) tailnetState(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.TailnetUp(ctx, r.PathValue("server")) })
}

func (a *connectAPI) takeServerOutOfTailnet(w http.ResponseWriter, r *http.Request) {
	server, f := r.PathValue("server"), force(r)
	name := a.s.serverName(server)
	noteDetail(r, name)
	a.job(w, "Take "+name+" out of its tailnet", func(ctx context.Context, l *lastLine) error { return a.m.LeaveTailnet(ctx, server, f, l) })
}

func (a *connectAPI) putSharedService(w http.ResponseWriter, r *http.Request) {
	var b connect.Service
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := b.Check(); err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, b.Name+" on "+a.s.serverName(b.Server))
	a.job(w, "Service "+b.Name, func(ctx context.Context, l *lastLine) error { return a.m.SaveService(ctx, b, l) })
}

// sharedServicesState answers for all services of one server, by their id.
func (a *connectAPI) sharedServicesState(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, func(ctx context.Context) (any, error) { return a.m.ServicesUp(ctx, r.PathValue("server")) })
}

func (a *connectAPI) deleteSharedService(w http.ResponseWriter, r *http.Request) {
	id, f := r.PathValue("service"), force(r)
	a.job(w, "Delete a service", func(ctx context.Context, l *lastLine) error { return a.m.DeleteService(ctx, id, f, l) })
}
