# Third-Party Licenses

ResultV includes the following third-party components. All other code is
licensed under GPL-3.0 — see [LICENSE](LICENSE).

---

## getlantern/systray

- **Source**: https://github.com/getlantern/systray v1.2.2
- **Location**: `internal/getlantern_systray/`
- **License**: Apache-2.0 (see `internal/getlantern_systray/LICENSE`)

The vendored copy has been modified by ResultV. Original package comment:
> Package systray is a cross-platform Go library to place an icon and menu
> in the notification area.

---

## shtorm-7/wireguard-go

- **Source**: https://github.com/shtorm-7/wireguard-go v0.0.8-extended-1.6.3
- **Location**: `third_party/wireguard-go/` (wired in via `replace` in `go.mod`)
- **License**: MIT (see `third_party/wireguard-go/LICENSE`)

The vendored copy has been modified by ResultV. A handshake retry on a bind
without a fixed port moves to a fresh source port (`device/timers.go`), and a
rebind restarts handshakes still awaiting an answer (`device/device.go`).
`device/rebind_handshake_test.go` covers both. `device/padding_test.go` was
dropped and `device/endpoint_resolver_test.go` adjusted because they do not
compile against the fork.

---

## SagerNet/sing-quic

- **Source**: https://github.com/SagerNet/sing-quic v0.7.2-0.20261207120018-a512d1004402
- **Location**: `third_party/sing-quic/` (wired in via `replace` in `go.mod`)
- **License**: MIT (see `third_party/sing-quic/LICENSE`)

The vendored copy has been modified by ResultV for Hysteria2 stability and UDP
streaming: synchronous datagram dispatch (`hysteria2/client_packet.go`),
increased UDP receive channel and MTU (`hysteria2/packet.go`), and single-retry
stale-session dial handling (`hysteria2/client.go`, covered by
`hysteria2/client_dial_retry_test.go`).

---

## Go module dependencies

All other dependencies are consumed as normal Go modules and are not
vendored into this repository. Their licenses are reproduced in the module
cache (`go env GOMODCACHE`) and can be audited with:

```
go-licenses report ./...
```

Key dependency licenses:
| Module | License |
|--------|---------|
| github.com/sagernet/sing-box | GPL-3.0 |
| github.com/sagernet/sing | MIT |
| github.com/sagernet/sing-tun | MIT |
| github.com/sagernet/sing-quic | MIT |
| github.com/sagernet/quic-go | MIT |
| github.com/sagernet/gvisor | Apache-2.0 |
| github.com/wailsapp/wails | MIT |
| golang.org/x/sys | BSD-3-Clause |
| github.com/getlantern/golog | Apache-2.0 |
| github.com/AdguardTeam/urlfilter | GPL-3.0 |
| github.com/AdguardTeam/gomitmproxy | MIT |
| github.com/AdguardTeam/golibs | Apache-2.0 |
