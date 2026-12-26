// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ProxyMode string

const (
	ProxyModeProxy  ProxyMode = "proxy"
	ProxyModeTunnel ProxyMode = "tunnel"
)

type ProxyConfig struct {
	ID       string `json:"id,omitempty"`
	IP       string `json:"ip"`
	Port     int    `json:"port"`
	Type     string `json:"type"`
	Username string `json:"username"`
	Password string `json:"password"`

	URI             string          `json:"uri,omitempty"`
	Extra           json.RawMessage `json:"extra,omitempty"`
	SubscriptionURL string          `json:"subscriptionUrl,omitempty"`

	// RealityMLKEM puts the X25519MLKEM768 key share into a Reality ClientHello.
	// Learned per node, see reality_mlkem.go. Not serialized.
	RealityMLKEM bool `json:"-"`
}

type EngineConfig struct {
	Proxy        ProxyConfig
	Mode         ProxyMode
	ListenAddr   string
	RoutingMode  RoutingMode
	Whitelist    []string
	AppWhitelist []string
	AdBlock              bool
	AdBlockBypassDomains []string
	KillSwitch   bool
	LocalPort    int
	DNSServers   []string
	TunIPv4      string
	TunIPv6      string
	DataDir      string
	// IsAndroid must be set to true when building a config for Android.
	// We cannot rely on runtime.GOOS because gomobile bind compiles on the
	// host OS (Windows/Linux/macOS), so runtime.GOOS is never "android".
	IsAndroid bool
	// IPv6 enables dual-stack: TUN gets an IPv6 address, DNS resolves AAAA,
	// and IPv6 traffic is routed through the tunnel. Off by default —
	// matches the historical Android behaviour where strategy was forced
	// to ipv4_only and only the v4 TUN address was attached.
	IPv6 bool
	// BypassLAN routes RFC1918 / link-local / multicast traffic to the
	// `direct` outbound instead of through the proxy. Lets users access
	// their printer / NAS / router admin while the VPN is up.
	BypassLAN bool
	// LogLevel overrides sing-box's log.level. Empty → "info" in
	// release-style builds, "debug" only when explicitly requested. The
	// mobile wrapper used to hardcode debug; that was too chatty for ship.
	LogLevel string
	// SmartMode (Antizapret) routes only blocked / listed domains through
	// the proxy; everything else goes direct. The blocked list comes from
	// [SmartBlockedDomains], populated by the caller (typically the
	// blocked_provider HTTP fetcher) — we no longer rely on sing-box's
	// remote rule_set because the upstream geosite-category-blocked.srs
	// release was renamed/removed in 2026.
	SmartMode bool
	// SmartBlockedDomains is the resolved list of domains that should
	// route through the proxy when [SmartMode] is on. Each entry is a
	// suffix-matched domain (e.g. "instagram.com" matches "x.instagram.com").
	// Empty + SmartMode=true means the user enabled Smart but no list was
	// fetched yet — fall back to Global (final=proxy) until the list arrives.
	SmartBlockedDomains []string
	// SmartBlockedCIDRs is the IP-subnet half of the Smart block-list
	// (Telegram MTProto data centers, Discord voice), from
	// LoadCachedBlockedCIDRs / ResolveBlockedCIDRs. Telegram's native client
	// dials these addresses directly — no domain, no TLS SNI — so no
	// domain-suffix rule and no rule-set can ever match them; only an ip_cidr
	// rule on the destination pulls that traffic into the tunnel. Smart-only.
	SmartBlockedCIDRs []string
	// AdaptiveSmart включает FakeIP: без имени в назначении реле учится по
	// адресам, а те в domain_suffix не совпадают ни с чем.
	AdaptiveSmart bool
}

type Engine interface {
	Start(ctx context.Context, cfg EngineConfig) error

	Stop() error

	IsRunning() bool

	GetTrafficStats() (up, down int64)
}

type SingBoxConfig struct {
	Log          *SBLog          `json:"log,omitempty"`
	DNS          *SBDNS          `json:"dns,omitempty"`
	Endpoints    []SBEndpoint    `json:"endpoints,omitempty"`
	Inbounds     []SBInbound     `json:"inbounds"`
	Outbounds    []SBOutbound    `json:"outbounds"`
	Route        *SBRoute        `json:"route,omitempty"`
	Experimental *SBExperimental `json:"experimental,omitempty"`
}

type SBExperimental struct {
	CacheFile *SBCacheFile `json:"cache_file,omitempty"`
	ClashAPI  *SBClashAPI  `json:"clash_api,omitempty"`
}

// SBClashAPI flips on sing-box's clash-style traffic manager. We don't
// expose the HTTP controller (no `external_controller`); the in-process
// libbox CommandClient reads the same TrafficManager via its status
// subscription, which is all the Android UI needs.
type SBClashAPI struct {
	ExternalController string `json:"external_controller,omitempty"`
}

type SBCacheFile struct {
	Enabled bool   `json:"enabled,omitempty"`
	Path    string `json:"path,omitempty"`
	// StoreFakeIP сохраняет соответствие «фейковый адрес → имя». Обязателен
	// везде, где выпущен сервер fakeip: без него перезагрузка на месте теряет
	// таблицу, и каждое живое соединение падает с «missing fakeip record».
	StoreFakeIP bool `json:"store_fakeip,omitempty"`
}

type SBLog struct {
	Level    string `json:"level"`
	Disabled bool   `json:"disabled"`
}

type SBDNS struct {
	Servers []SBDNSServer `json:"servers"`
	Rules   []SBDNSRule   `json:"rules,omitempty"`
	// Final names the DNS server used when no rule matches. sing-box falls
	// back to the first server when it is empty, which is the tunnel resolver
	// here — so this is only ever set when the traffic split says otherwise.
	Final    string `json:"final,omitempty"`
	Strategy string `json:"strategy,omitempty"`
	// Optimistic меняет немного протухшести на резолвер, который никогда не
	// блокируется на истёкшей записи. Задаётся только через newSBDNS.
	Optimistic *SBDNSOptimistic `json:"optimistic,omitempty"`
}

// SBDNSOptimistic настраивает оптимистичный DNS-кэш sing-box 1.14: истёкшая
// запись отдаётся сразу, а обновление идёт фоном. Ядро отвергает эту опцию
// вместе с disable_cache и disable_expire — ни ту, ни другую клиент не эмитит.
type SBDNSOptimistic struct {
	Enabled bool   `json:"enabled,omitempty"`
	Timeout string `json:"timeout,omitempty"`
}

// newSBDNS собирает блок DNS так, чтобы общие для всех режимов опции нельзя
// было забыть в одном из выходов buildDNS.
//
// Окно названо, а не оставлено на дефолт: ядро отдавало бы протухший ответ трое
// суток, что переживает любую смену сети, которую делает человек. Шесть часов
// покрывают ночь со спящим телефоном, а переход между Wi-Fi и мобильной сетью
// обновляет кэш задолго до исхода окна.
func newSBDNS(servers []SBDNSServer) *SBDNS {
	return &SBDNS{
		Servers:    servers,
		Optimistic: &SBDNSOptimistic{Enabled: true, Timeout: "6h"},
	}
}

type SBDNSServer struct {
	Type            string `json:"type"`
	Tag             string `json:"tag"`
	Server          string `json:"server,omitempty"`
	ServerPort      int    `json:"server_port,omitempty"`
	Detour          string `json:"detour,omitempty"`

	// Servers/Strategy/Timeout настраивают сервер типа "fallback": своего
	// адреса у него нет, только теги серверов, которые пробуются по порядку,
	// каждый в границах Timeout. См. tunnelDNSResolver.
	Servers  []string `json:"servers,omitempty"`
	Strategy string   `json:"strategy,omitempty"`
	Timeout  string   `json:"timeout,omitempty"`

	// throughDetour помечает fallback-обёртку, все ноги которой идут через
	// этот детур. Никогда не сериализуется — ядро добирается до ног по тегам, —
	// нужен для того, чтобы поиск по детуру называл обёртку, а не одну из ног.
	throughDetour string `json:"-"`

	// Predefined засевает статический сервер типа "hosts": имя → готовый
	// список адресов. Нужен пробе пинга: её одноразовый движок работает без
	// платформенного интерфейса libbox, а значит и без резолвера, который тот
	// даёт, — имя узла ему приходится приносить уже разрешённым.
	Predefined map[string][]string `json:"predefined,omitempty"`

	// DomainResolver поднимает резолвер, который сам адресован именем. Без
	// детура, за которым можно спрятаться, sing-box 1.14 отказывается строить
	// для такого сервера дайлер вообще — "missing domain resolver for domain
	// server address", — так что это не предупреждение, а разница между
	// движком, который стартует, и движком, который нет.
	DomainResolver string `json:"domain_resolver,omitempty"`

	// Inet4Range/Inet6Range задают пулы сервера типа "fakeip". Читает их
	// только он; остальные типы поля игнорируют.
	Inet4Range string `json:"inet4_range,omitempty"`
	Inet6Range string `json:"inet6_range,omitempty"`
}

type SBDNSRule struct {
	Domain       []string `json:"domain,omitempty"`
	DomainSuffix []string `json:"domain_suffix,omitempty"`
	RuleSet      []string `json:"rule_set,omitempty"`
	Server       string   `json:"server,omitempty"`
	Action       string   `json:"action,omitempty"`
	// QueryType сужает правило до типов вопроса. Фейковый ответ способен
	// подменить только A и AAAA, поэтому правило FakeIP ограничено ими.
	QueryType []string `json:"query_type,omitempty"`
}

type SBInbound struct {
	Type                string   `json:"type"`
	Tag                 string   `json:"tag"`
	Listen              string   `json:"listen,omitempty"`
	ListenPort          int      `json:"listen_port,omitempty"`
	MTU                 uint32   `json:"mtu,omitempty"`
	Address             []string `json:"address,omitempty"`
	Stack               string   `json:"stack,omitempty"`
	AutoRoute           bool     `json:"auto_route,omitempty"`
	StrictRoute         bool     `json:"strict_route,omitempty"`
	RouteExcludeAddress []string `json:"route_exclude_address,omitempty"`

	// UDPMapping и UDPFiltering заменили endpoint_independent_nat, который
	// sing-box 1.14 оставил в схеме, но перестал читать. Молча забытая ручка
	// хуже удалённой: конфиг по-прежнему разбирается, меняется только
	// поведение. Оба принимают "endpoint_independent", "address_dependent" или
	// "address_and_port_dependent".
	//
	// Endpoint-independent позволяет нескольким назначениям делить NAT-слоты
	// одной пары (адрес источника, порт источника) вместо слота на каждое
	// назначение: под штормом QUIC-ретраев браузера по десяткам адресов CDN из
	// одного эфемерного порта это пропорционально сокращает число слотов. Оно
	// же — новый дефолт ядра, противоположный тому, что делала 1.13 при
	// отсутствии поля, поэтому обе ветки в BuildTunnelModeConfig говорят своё
	// значение вслух, а не наследуют его.
	UDPMapping   string `json:"udp_mapping,omitempty"`
	UDPFiltering string `json:"udp_filtering,omitempty"`

	// UDPNATMax ограничивает, сколько слотов UDP NAT инбаунд TUN держит
	// одновременно. Таймаут ограничивает только время жизни мёртвого потока;
	// под штормами ретраев, в которых этот клиент живёт — браузер
	// переоткрывает рукопожатия QUIC, которые роняют на UDP/443, — таблица
	// растёт быстрее, чем дренируется. Эндпоинтам не ставится: они держат своё
	// состояние сессии, и голодание таблицы инбаунда у них — та же ошибка, что
	// однажды уронила живой туннель таймаутом.
	UDPNATMax uint32 `json:"udp_nat_max,omitempty"`

	// DNSMode говорит, как TUN обходится с DNS: "disabled", "native" (задать
	// DNS платформы на интерфейсе) или "hijack" (native плюс перехват
	// DNS-трафика). 1.14 по умолчанию hijack — это то, на что клиент опирался
	// всегда; записано здесь, чтобы будущий дефолт не сдвинул это молча, как
	// сдвинул endpoint_independent_nat. Адрес перехвата не задаётся: ядро
	// выводит его из адреса TUN, как было до появления опции.
	DNSMode string `json:"dns_mode,omitempty"`
}

type SBOutbound struct {
	Detour string `json:"detour,omitempty"`
	Type       string           `json:"type"`
	Tag        string           `json:"tag"`
	Server     string           `json:"server,omitempty"`
	ServerPort int              `json:"server_port,omitempty"`
	// DomainResolver называет сервер DNS, который резолвит Server, когда тот
	// домен, а не литерал. Какой именно тег сюда попадает и почему поле вообще
	// существует — см. serverDomainResolverTag. Для литерального адреса пусто:
	// ядро тогда не строит resolve-дайлер вовсе.
	DomainResolver string           `json:"domain_resolver,omitempty"`
	Username       string           `json:"username,omitempty"`
	Password   string           `json:"password,omitempty"`
	Method     string           `json:"method,omitempty"`
	Version    string           `json:"version,omitempty"`
	UUID       string           `json:"uuid,omitempty"`
	AlterId    int              `json:"alter_id,omitempty"`
	Flow       string           `json:"flow,omitempty"`
	PacketEncoding      string `json:"packet_encoding,omitempty"`
	GlobalPadding       bool   `json:"global_padding,omitempty"`
	AuthenticatedLength bool   `json:"authenticated_length,omitempty"`
	Security            string `json:"security,omitempty"`
	UpMbps     int              `json:"up_mbps,omitempty"`
	DownMbps   int              `json:"down_mbps,omitempty"`
	Obfs       *SBHysteria2Obfs `json:"obfs,omitempty"`

	TLS       *SBOutboundTLS       `json:"tls,omitempty"`
	Transport *SBOutboundTransport `json:"transport,omitempty"`

	DomainStrategy string `json:"domain_strategy,omitempty"`

	// Shadowsocks SIP003 plugin.
	Plugin        string `json:"plugin,omitempty"`
	PluginOptions string `json:"plugin_opts,omitempty"`
	// Строка VLESS Encryption — раньше терялась молча.
	Encryption string `json:"encryption,omitempty"`
	// Hysteria2 port hopping.
	ServerPorts     []string     `json:"server_ports,omitempty"`
	HopInterval     string       `json:"hop_interval,omitempty"`
	HopIntervalMax  string       `json:"hop_interval_max,omitempty"`
	IdleTimeout     string       `json:"idle_timeout,omitempty"`
	KeepAlivePeriod string       `json:"keep_alive_period,omitempty"`
	Multiplex       *SBMultiplex `json:"multiplex,omitempty"`

	// urltest/selector group fields (mobile kill-switch only; omitempty keeps
	// every existing outbound's JSON byte-identical).
	Outbounds []string `json:"outbounds,omitempty"`
	URL       string   `json:"url,omitempty"`
	Interval  string   `json:"interval,omitempty"`
}

type SBMultiplex struct {
	Enabled        bool   `json:"enabled,omitempty"`
	Protocol       string `json:"protocol,omitempty"`
	MaxConnections int    `json:"max_connections,omitempty"`
	MinStreams     int    `json:"min_streams,omitempty"`
	MaxStreams     int    `json:"max_streams,omitempty"`
	Padding        bool   `json:"padding,omitempty"`
}

type SBHysteria2Obfs struct {
	Type          string `json:"type,omitempty"`
	Password      string `json:"password,omitempty"`
	MinPacketSize int    `json:"min_packet_size,omitempty"`
	MaxPacketSize int    `json:"max_packet_size,omitempty"`
}

type SBOutboundTLS struct {
	Enabled               bool           `json:"enabled"`
	DisableSNI            bool           `json:"disable_sni,omitempty"`
	ServerName            string         `json:"server_name,omitempty"`
	Insecure              bool           `json:"insecure,omitempty"`
	ALPN                  []string       `json:"alpn,omitempty"`
	MinVersion            string         `json:"min_version,omitempty"`
	MaxVersion            string         `json:"max_version,omitempty"`
	CipherSuites          []string       `json:"cipher_suites,omitempty"`
	CurvePreferences      []string       `json:"curve_preferences,omitempty"`
	Fragment              bool           `json:"fragment,omitempty"`
	FragmentFallbackDelay string         `json:"fragment_fallback_delay,omitempty"`
	RecordFragment        bool           `json:"record_fragment,omitempty"`
	Spoof                 string         `json:"spoof,omitempty"`
	SpoofMethod           string         `json:"spoof_method,omitempty"`
	ECH                   *SBOutboundECH `json:"ech,omitempty"`
	UTLS                  *SBUTLS        `json:"utls,omitempty"`
	Reality               *SBReality     `json:"reality,omitempty"`
	// HandshakeTimeout is set for hysteria2 only, see hysteria2HandshakeTimeout.
	HandshakeTimeout string `json:"handshake_timeout,omitempty"`

	CertificatePublicKeySHA256 [][]byte `json:"certificate_public_key_sha256,omitempty"`
}

type SBOutboundECH struct {
	Enabled         bool     `json:"enabled,omitempty"`
	Config          []string `json:"config,omitempty"`
	QueryServerName string   `json:"query_server_name,omitempty"`
}

type SBEndpoint struct {
	Type          string              `json:"type"`
	Tag           string              `json:"tag"`
	Detour        string              `json:"detour,omitempty"`
	// DomainResolver — то же требование 1.14, что и у SBOutbound: эндпоинт
	// набирает свой адрес сам. См. serverDomainResolverTag.
	DomainResolver string             `json:"domain_resolver,omitempty"`
	System        bool                `json:"system,omitempty"`
	Name          string              `json:"name,omitempty"`
	MTU           int                 `json:"mtu,omitempty"`
	Address       []string            `json:"address,omitempty"`
	PrivateKey    string              `json:"private_key,omitempty"`
	ListenPort    int                 `json:"listen_port,omitempty"`
	Peers         []SBWireGuardPeer   `json:"peers,omitempty"`
	UDPTimeout    string              `json:"udp_timeout,omitempty"`
	Workers       int                 `json:"workers,omitempty"`
	DisablePauses bool                `json:"disable_pauses,omitempty"`
	Amnezia       *SBWireGuardAmnezia `json:"amnezia,omitempty"`
}

type SBWireGuardPeer struct {
	Address                     string   `json:"address,omitempty"`
	Port                        int      `json:"port,omitempty"`
	PublicKey                   string   `json:"public_key,omitempty"`
	PreSharedKey                string   `json:"pre_shared_key,omitempty"`
	AllowedIPs                  []string `json:"allowed_ips,omitempty"`
	PersistentKeepaliveInterval int      `json:"persistent_keepalive_interval,omitempty"`
	Reserved                    []int    `json:"reserved,omitempty"`
}

type SBWireGuardAmnezia struct {
	RandomTrailers bool `json:"random_trailers,omitempty"`
	DisableCookies bool `json:"disable_cookies,omitempty"`
	JC    int    `json:"jc,omitempty"`
	JMin  int    `json:"jmin,omitempty"`
	JMax  int    `json:"jmax,omitempty"`
	S1    int    `json:"s1,omitempty"`
	S2    int    `json:"s2,omitempty"`
	S3    int    `json:"s3,omitempty"`
	S4    int    `json:"s4,omitempty"`
	// H1-H4 are emitted as strings ("N" or "low-high") so that
	// upstream sing-box-extended (>= v1.13.11-extended-2.0.0) can
	// parse them into *Xbadoption.Range and randomize per packet
	// for AmneziaWG 2.0 H-range support.
	H1    string `json:"h1,omitempty"`
	H2    string `json:"h2,omitempty"`
	H3    string `json:"h3,omitempty"`
	H4    string `json:"h4,omitempty"`
	I1 string `json:"i1,omitempty"`
	I2 string `json:"i2,omitempty"`
	I3 string `json:"i3,omitempty"`
	I4 string `json:"i4,omitempty"`
	I5 string `json:"i5,omitempty"`

	// AmneziaWG 3.0, available from sing-box-extended
	// v1.13.16-extended-2.6.1 onwards. HeaderProtectionKey is base64 (the
	// core decodes it to hex itself); the rest are emitted as strings so
	// upstream parses them into *badoption.Range[uint32], which accepts
	// both "N" and "low-high".
	//
	// There are deliberately no J1-J3 / ITime fields: 2.6.1 removed them
	// from option.WireGuardAmnezia, and the root decoder runs with
	// DisallowUnknownFields, so emitting one would now fail the *entire*
	// config rather than a single endpoint.
	HeaderProtectionKey    string `json:"header_protection_key,omitempty"`
	ContentPaddingAddition string `json:"content_padding_addition,omitempty"`
	RekeyAfterTime         string `json:"rekey_after_time,omitempty"`
	RekeyTimeout           string `json:"rekey_timeout,omitempty"`
	RejectAfterTime        string `json:"reject_after_time,omitempty"`
	KeepaliveTimeout       string `json:"keepalive_timeout,omitempty"`
	MaxHandshakeAttempts   string `json:"max_handshake_attempts,omitempty"`
}

type SBUTLS struct {
	Enabled     bool   `json:"enabled"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

type SBReality struct {
	Enabled   bool   `json:"enabled"`
	PublicKey string `json:"public_key"`
	ShortID   string `json:"short_id,omitempty"`
	SpiderX   string `json:"spider_x,omitempty"`

	// REALITY servers since Xray-core v26.9.8 reject a ClientHello without
	// the X25519MLKEM768 key share; see reality_mlkem.go.
	SupportX25519MLKEM768 bool `json:"support_x25519mlkem768,omitempty"`
}

type SBOutboundTransport struct {
	Type          string            `json:"type"`
	Path          string            `json:"path,omitempty"`
	Host          string            `json:"host,omitempty"`
	ServiceName   string            `json:"service_name,omitempty"`
	Authority     string            `json:"authority,omitempty"`
	Mode          string            `json:"mode,omitempty"`
	XPaddingBytes string            `json:"x_padding_bytes,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`

	MaxEarlyData        int    `json:"max_early_data,omitempty"`
	EarlyDataHeaderName string `json:"early_data_header_name,omitempty"`

	UplinkHTTPMethod     string          `json:"uplink_http_method,omitempty"`
	NoGRPCHeader         *bool           `json:"no_grpc_header,omitempty"`
	IdleTimeout          string          `json:"idle_timeout,omitempty"`
	PingTimeout          string          `json:"ping_timeout,omitempty"`
	PermitWithoutStream  bool            `json:"permit_without_stream,omitempty"`
	Method               string          `json:"method,omitempty"`
	NoSSEHeader          *bool           `json:"no_sse_header,omitempty"`
	ScMaxEachPostBytes   json.RawMessage `json:"sc_max_each_post_bytes,omitempty"`
	ScMinPostsIntervalMs json.RawMessage `json:"sc_min_posts_interval_ms,omitempty"`
	ScStreamUpServerSecs json.RawMessage `json:"sc_stream_up_server_secs,omitempty"`
	Xmux                 json.RawMessage `json:"xmux,omitempty"`

	// xhttp padding obfuscation (sing-box-extended >= 1.13.x-extended-2.x).
	// With x_padding_obfs_mode off the core hardcodes the classic
	// Referer/x_padding pair; with it on, the padding carrier (cookie /
	// header / query / queryInHeader), its key/header name and the filler
	// alphabet come from the node config and must match the server side.
	// Everything is omitempty: a node that says nothing about padding obfs
	// produces exactly the same JSON as before.
	XPaddingObfsMode  *bool  `json:"x_padding_obfs_mode,omitempty"`
	XPaddingKey       string `json:"x_padding_key,omitempty"`
	XPaddingHeader    string `json:"x_padding_header,omitempty"`
	XPaddingPlacement string `json:"x_padding_placement,omitempty"`
	XPaddingMethod    string `json:"x_padding_method,omitempty"`

	// The rest of the xhttp obfuscation profile (sing-box-extended). These decide
	// where the session id, the sequence number and the uplink payload ride, so a
	// server running an obfs profile only matches when the client mirrors it.
	// session/seq placement: path|cookie|header|query. uplink_data_placement:
	// auto|body always, cookie|header only in packet-up mode — the core validates
	// all of them while decoding the config.
	SessionPlacement     string          `json:"session_placement,omitempty"`
	SessionKey           string          `json:"session_key,omitempty"`
	SeqPlacement         string          `json:"seq_placement,omitempty"`
	SeqKey               string          `json:"seq_key,omitempty"`
	UplinkDataPlacement  string          `json:"uplink_data_placement,omitempty"`
	UplinkDataKey        string          `json:"uplink_data_key,omitempty"`
	SessionIDTable       string          `json:"session_id_table,omitempty"`
	SessionIDLength      json.RawMessage `json:"session_id_length,omitempty"`
	UplinkChunkSize      json.RawMessage `json:"uplink_chunk_size,omitempty"`
	CongestionController string           `json:"congestion_controller,omitempty"`
	CWND                 int              `json:"cwnd,omitempty"`
	ScMaxBufferedPosts   int64            `json:"sc_max_buffered_posts,omitempty"`
	Download             *SBXHTTPDownload `json:"download,omitempty"`

	// mKCP (type "mkcp" in sing-box, "kcp" in Xray links). UDP-based, no TLS
	// framing involved — an unmapped network used to fall through to raw TCP,
	// which cannot talk to a mKCP server at all.
	MTU              int    `json:"mtu,omitempty"`
	TTI              int    `json:"tti,omitempty"`
	UplinkCapacity   int    `json:"uplink_capacity,omitempty"`
	DownlinkCapacity int    `json:"downlink_capacity,omitempty"`
	Congestion       bool   `json:"congestion,omitempty"`
	ReadBufferSize   int    `json:"read_buffer_size,omitempty"`
	WriteBufferSize  int    `json:"write_buffer_size,omitempty"`
	HeaderType       string `json:"header_type,omitempty"`
	Seed             string `json:"seed,omitempty"`
}

// SBXHTTPDownload mirrors sing-box-extended's option.V2RayXHTTPDownloadOptions
// for split uplink/downlink XHTTP profiles (Xray downloadSettings / sing-box
// transport.download).
type SBXHTTPDownload struct {
	Server               string            `json:"server,omitempty"`
	ServerPort           int               `json:"server_port,omitempty"`
	TLS                  *SBOutboundTLS    `json:"tls,omitempty"`
	Host                 string            `json:"host,omitempty"`
	Path                 string            `json:"path,omitempty"`
	Headers              map[string]string `json:"headers,omitempty"`
	XPaddingBytes        string            `json:"x_padding_bytes,omitempty"`
	NoGRPCHeader         *bool             `json:"no_grpc_header,omitempty"`
	NoSSEHeader          *bool             `json:"no_sse_header,omitempty"`
	ScMaxEachPostBytes   json.RawMessage   `json:"sc_max_each_post_bytes,omitempty"`
	ScMinPostsIntervalMs json.RawMessage   `json:"sc_min_posts_interval_ms,omitempty"`
	ScMaxBufferedPosts   int64             `json:"sc_max_buffered_posts,omitempty"`
	ScStreamUpServerSecs json.RawMessage   `json:"sc_stream_up_server_secs,omitempty"`
	Xmux                 json.RawMessage   `json:"xmux,omitempty"`
	XPaddingObfsMode     *bool             `json:"x_padding_obfs_mode,omitempty"`
	XPaddingKey          string            `json:"x_padding_key,omitempty"`
	XPaddingHeader       string            `json:"x_padding_header,omitempty"`
	XPaddingPlacement    string            `json:"x_padding_placement,omitempty"`
	XPaddingMethod       string            `json:"x_padding_method,omitempty"`
	UplinkHTTPMethod     string            `json:"uplink_http_method,omitempty"`
	SessionPlacement     string            `json:"session_placement,omitempty"`
	SessionKey           string            `json:"session_key,omitempty"`
	SeqPlacement         string            `json:"seq_placement,omitempty"`
	SeqKey               string            `json:"seq_key,omitempty"`
	UplinkDataPlacement  string            `json:"uplink_data_placement,omitempty"`
	UplinkDataKey        string            `json:"uplink_data_key,omitempty"`
	UplinkChunkSize      json.RawMessage   `json:"uplink_chunk_size,omitempty"`
	SessionIDTable       string            `json:"session_id_table,omitempty"`
	SessionIDLength      json.RawMessage   `json:"session_id_length,omitempty"`
	CongestionController string            `json:"congestion_controller,omitempty"`
	CWND                 int               `json:"cwnd,omitempty"`
}

type SBRoute struct {
	Rules      []SBRouteRule    `json:"rules,omitempty"`
	RuleSet    []SBRouteRuleSet `json:"rule_set,omitempty"`
	Final      string           `json:"final,omitempty"`
	AutoDetect bool             `json:"auto_detect_interface,omitempty"`
}

// SBRouteRuleSet describes a remote (or local) sing-box rule_set. Used by
// Smart-mode routing to pull e.g. the Antizapret / Russia-blocked list and
// match only those domains for proxy routing.
type SBRouteRuleSet struct {
	Type           string `json:"type"`
	Tag            string `json:"tag"`
	Format         string `json:"format,omitempty"`
	URL            string `json:"url,omitempty"`
	Path           string `json:"path,omitempty"`
	DownloadDetour string `json:"download_detour,omitempty"`
	UpdateInterval string `json:"update_interval,omitempty"`
}

type SBRouteRule struct {
	Type  string        `json:"type,omitempty"`
	Mode  string        `json:"mode,omitempty"`
	Rules []SBRouteRule `json:"rules,omitempty"`
	Protocol []string `json:"protocol,omitempty"`
	// Inbound матчит по тегу инбаунда, через который соединение вошло.
	// Нужно ровно одному правилу — тому, что выводит туннельную ногу реле
	// прямо в proxy: без него нога попала бы под общее правило «остальное в
	// реле» и соединение закольцевалось бы само на себя.
	Inbound          []string `json:"inbound,omitempty"`
	Network          []string `json:"network,omitempty"`
	Port             []int    `json:"port,omitempty"`
	Domain           []string `json:"domain,omitempty"`
	DomainSuffix     []string `json:"domain_suffix,omitempty"`
	IPCidr           []string `json:"ip_cidr,omitempty"`
	ProcessName      []string `json:"process_name,omitempty"`
	ProcessPathRegex []string `json:"process_path_regex,omitempty"`
	// PackageName matches Android app package names. Requires the platform
	// interface to resolve the connection owner (libbox FindProcessInfo);
	// desktop builds never set it.
	PackageName []string `json:"package_name,omitempty"`
	RuleSet     []string `json:"rule_set,omitempty"`
	Outbound    string   `json:"outbound,omitempty"`
	Action      string   `json:"action,omitempty"`
	Method      string   `json:"method,omitempty"`
	// OverrideAddress / OverridePort rewrite the destination of a matched
	// connection before it is dialed (sing-box `route` action options). The
	// stream itself is passed through untouched, which is what distinguishes
	// this from routing to an `http` outbound: the latter would emit its own
	// CONNECT for the matched destination instead of letting the client's
	// bytes reach the target. Used by the mobile browser ad-block redirect.
	OverrideAddress string `json:"override_address,omitempty"`
	OverridePort    int    `json:"override_port,omitempty"`
}

func effectiveDataDir(cfg EngineConfig) string {
	if cfg.DataDir != "" {
		return cfg.DataDir
	}
	return resultProxyDataDir()
}

// storeFakeIP просит сохранить таблицу «фейковый адрес → имя» на диск. Имеет
// смысл только вместе с живым сервером fakeip: без него перезагрузка на месте
// теряет таблицу, и каждое живое соединение падает с «missing fakeip record».
func buildExperimentalCache(dataDir string, storeFakeIP bool) *SBExperimental {
	if dataDir == "" {
		// Even without a writable cache, enable clash_api so the libbox
		// status subscription has a TrafficManager to read.
		return &SBExperimental{
			ClashAPI: &SBClashAPI{},
		}
	}
	return &SBExperimental{
		CacheFile: &SBCacheFile{
			Enabled:     true,
			Path:        filepath.Join(dataDir, "sing-box-cache.db"),
			StoreFakeIP: storeFakeIP,
		},
		// clash_api with no external_controller spins up the in-process
		// TrafficManager (uplink/downlink/connection counts) without
		// opening any TCP port. The mobile UI consumes it via the libbox
		// CommandClient status subscription; desktop will keep ignoring
		// it because it tracks bytes through its own trafficTracker on
		// the sing-box adapter callbacks.
		ClashAPI: &SBClashAPI{},
	}
}

func appWhitelistPathRegexes(names []string) []string {
	seen := make(map[string]struct{}, len(names))
	var out []string
	for _, w := range names {
		n := strings.TrimSpace(w)
		if n == "" {
			continue
		}
		key := strings.ToLower(n)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		esc := regexp.QuoteMeta(n)
		out = append(out, `(?i)(^|[\\/])`+esc+`$`)
	}
	return out
}

func BuildProxyModeConfig(cfg EngineConfig) SingBoxConfig {
	port := cfg.LocalPort
	if port == 0 {
		port = getFreeLocalPort(14081)
	}

	host, _ := splitHostPort(cfg.ListenAddr, "127.0.0.1", port)

	dd := effectiveDataDir(cfg)
	// DNS первым: в proxy-режиме тег резолвера узла — это тот транспорт, к
	// которому ядро потянулось бы само, поэтому назвать его до списка серверов
	// нельзя.
	dns := buildDNS(cfg)
	nodeResolver := serverDomainResolverTag(cfg.Proxy, ProxyModeProxy, dns)
	config := SingBoxConfig{
		Log:       &SBLog{Level: "error", Disabled: true},
		DNS:       dns,
		Endpoints: buildEndpoints(cfg.Proxy, nodeResolver),
		Inbounds: []SBInbound{{
			Type:       "mixed",
			Tag:        "mixed-in",
			Listen:     host,
			ListenPort: port,
		}},
		Outbounds:    buildOutbounds(cfg.Proxy, nodeResolver, ""),
		Route:        buildRoute(cfg),
		// Proxy-режим не строит fakeip (buildDNS проверяет AdaptiveSmart только
		// в ветке ProxyModeTunnel) — store_fakeip здесь всегда лишний.
		Experimental: buildExperimentalCache(dd, false),
	}

	return config
}

func BuildTunnelModeConfig(cfg EngineConfig) SingBoxConfig {
	tunIPv4 := "172.19.0.1/30"
	if cfg.TunIPv4 != "" {
		tunIPv4 = cfg.TunIPv4
	}
	tunAddresses := []string{tunIPv4}
	// Dual-stack TUN when IPv6 is requested. Pick a fixed ULA prefix in
	// fc00::/7 (RFC 4193) — small /126 is enough for the point-to-point
	// link to gvisor, and stays out of any real on-link IPv6 the device
	// might be using.
	if cfg.IPv6 {
		tunIPv6 := "fdfe:dcba:9876::1/126"
		if cfg.TunIPv6 != "" {
			tunIPv6 = cfg.TunIPv6
		}
		tunAddresses = append(tunAddresses, tunIPv6)
	}
	tunStack := "gvisor"
	strictRoute := true

	pt := strings.ToUpper(strings.TrimSpace(cfg.Proxy.Type))

	// strict_route снят у эндпоинтов намеренно: их собственный UDP не должен
	// упираться в фильтры, отбрасывающие трафик мимо TUN.
	//
	// Стек TUN здесь НЕ переопределяется. Раньше WG и AWG прибивались к
	// "system" — решение приехало десктопным коммитом v3.0.0 и обоснования под
	// Android никогда не имело; на ПК этой ветки давно нет, стек там общий. На
	// sing-tun 0.9 системный стек на телефоне перестал обслуживать TCP: DNS и
	// QUIC идут, а TCP не открывается вовсе. Замер на живом AWG-узле: curl к
	// 1.1.1.1:443 — таймаут 15 с, 25 МБ — ноль байт за 60 с; на VLESS через
	// gvisor те же 25 МБ качаются за 3.5 с на том же телефоне и той же сети.
	if pt == "WIREGUARD" || pt == "AMNEZIAWG" {
		strictRoute = false
	}

	if pt == "HYSTERIA2" || pt == "TROJAN" || pt == "SS" || pt == "SHADOWSOCKS" {
		strictRoute = false
	}

	// Адрес узла исключается из TUN для ЛЮБОГО протокола, включая WireGuard и
	// AmneziaWG. Раньше они были вычтены из этого правила, и на ядре 1.14 это
	// клало туннель: без исключения собственный UDP узла входит в TUN и
	// выпускается обратно правилом, совпадающим с адресом сервера, — ядро
	// говорит это прямым текстом, "inbound packet connection to <server>:...",
	// — так что каждый байт пересекает инбаунд дважды: как полезная нагрузка и
	// как несущий её зашифрованный пакет. На 1.13 это лишь тратило работу;
	// sing-tun 0.9 перестроил обе таблицы NAT и поставил диспетчер потоков
	// перед каждым пакетом, и та же петля теперь душит сессию.
	//
	// Цена у исключения есть: узел, который CDN увёл бы на бэкенд вне
	// известного адреса, отправил бы своё рукопожатие в туннель, который сам же
	// и поднимает. Этот риск идентичен для всех остальных протоколов здесь, и
	// они живут с этим исключением давно.
	var routeExclude []string
	if serverIP := net.ParseIP(cfg.Proxy.IP); serverIP != nil {
		cidr := cfg.Proxy.IP + "/32"
		if serverIP.To4() == nil {
			cidr = cfg.Proxy.IP + "/128"
		}
		routeExclude = append(routeExclude, cidr)
	}

	dd := effectiveDataDir(cfg)
	// В туннельном режиме тег не зависит от собранного списка серверов — он
	// повторяет правило, которое buildDNS эмитит для того же домена, — поэтому
	// его можно назвать до блока DNS.
	nodeResolver := serverDomainResolverTag(cfg.Proxy, ProxyModeTunnel, nil)
	outbounds := buildOutbounds(cfg.Proxy, nodeResolver, directDomainResolverTag(cfg))

	// Default sing-box log level. `error` keeps logcat quiet on ship;
	// callers (mobile wrapper) can override via cfg.LogLevel for debug
	// builds where they want the REALITY/XHTTP transport noise.
	logLevel := strings.ToLower(strings.TrimSpace(cfg.LogLevel))
	if logLevel == "" {
		logLevel = "error"
	}

	tun := SBInbound{
		Type:                "tun",
		Tag:                 "tun-in",
		MTU:                 effectiveTunMTU(pt),
		Address:             tunAddresses,
		Stack:               tunStack,
		AutoRoute:           true,
		StrictRoute:         strictRoute,
		RouteExcludeAddress: routeExclude,
		DNSMode:             "hijack",
	}
	if pt != "WIREGUARD" && pt != "AMNEZIAWG" {
		tun.UDPMapping = "endpoint_independent"
		tun.UDPFiltering = "endpoint_independent"
		// 8192 — отправная величина, а не измеренная: она много выше того, что
		// держит обычный сёрфинг, поэтому потолок кусается только в шторм. Если
		// живой трафик начнёт в него упираться — UDP отваливается, а TCP цел —
		// поднять и записать, что заставило.
		tun.UDPNATMax = 8192
	} else {
		// То же поведение NAT, которое эта ветка имела до 1.14, теперь сказанное
		// явно, потому что дефолт ядра из-под неё ушёл.
		tun.UDPMapping = "address_and_port_dependent"
		tun.UDPFiltering = "address_and_port_dependent"
	}

	config := SingBoxConfig{
		Log:       &SBLog{Level: logLevel, Disabled: false},
		DNS:       buildDNS(cfg),
		Endpoints: buildEndpoints(cfg.Proxy, nodeResolver),
		Inbounds:  []SBInbound{tun},
		Outbounds:    outbounds,
		Route:        buildRoute(cfg),
		Experimental: buildExperimentalCache(dd, cfg.AdaptiveSmart),
	}

	return config
}

// defaultNonWGTunMTU caps the TUN interface MTU below Hysteria2's 4096-byte
// MaxUDPSize while keeping ~4 KiB TCP segments, avoiding oversized UDP packets
// that trigger DatagramTooLargeError on Hysteria2 or fragmented WebRTC bursts.
const defaultNonWGTunMTU uint32 = 4064

// effectiveTunMTU returns the TUN inbound MTU, letting RESULTV_TUN_MTU override
// the default (valid range 576..65535; out-of-range values are ignored).
// WireGuard/AmneziaWG endpoints manage their own MTU separately, so they leave
// the TUN inbound MTU unset unless overridden explicitly.
func effectiveTunMTU(proxyType string) uint32 {
	if raw := strings.TrimSpace(os.Getenv("RESULTV_TUN_MTU")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 576 && v <= 65535 {
			return uint32(v)
		}
	}
	switch strings.ToUpper(strings.TrimSpace(proxyType)) {
	case "WIREGUARD", "AMNEZIAWG":
		return 0
	default:
		return defaultNonWGTunMTU
	}
}

// serverDomainResolverTag называет сервер DNS, который обязан ответить за
// собственный адрес узла, — для поля domain_resolver на том аутбаунде или
// эндпоинте, который этот адрес набирает. Пусто, когда узел задан литералом:
// резолвить нечего, и ядро не строит resolve-дайлер.
//
// Зачем поле. sing-box 1.14 объявил удалённым набор домена без названного
// резолвера. На форке откат ещё жив и, более того, именно на его семантике
// стоит остальной конфиг: откат идёт по dns.rules, а это и есть то, чем
// заблокированный домен уходит через туннель. Поэтому
// route.default_domain_resolver намеренно не задаётся (см.
// TestRouteNeverNamesADefaultDomainResolver), а узел — единственный набор, где
// правильный ответ известен до всяких правил, — называется явно.
//
// Какой тег. В туннельном режиме ответ повторяет правило, которое buildDNS уже
// эмитит для этого же домена: системный резолвер "local". Он не должен ехать по
// туннелю — туннель и открывается этим набором.
//
// В proxy-режиме нет TUN, системный резолвер никуда не перенаправлен, и "local"
// отдал бы домен узла провайдеру открытым текстом. Тег — тот, что ядро выбрало
// бы само: первый зарегистрированный транспорт. Включение поля там не меняет
// ничего, кроме снятия deprecation.
func serverDomainResolverTag(proxy ProxyConfig, mode ProxyMode, dns *SBDNS) string {
	if proxy.IP == "" || net.ParseIP(proxy.IP) != nil {
		return ""
	}
	if mode == ProxyModeTunnel {
		return "local"
	}
	if dns != nil && len(dns.Servers) > 0 {
		return dns.Servers[0].Tag
	}
	return ""
}

// buildOutbounds собирает список аутбаундов. domainResolver — тег из
// serverDomainResolverTag, он ложится на аутбаунд самого узла; directResolver —
// ответ directDomainResolverTag для "direct", пустой, пока FakeIP выключен.
// Зачем он вообще нужен — см. directDomainResolverTag.
func buildOutbounds(proxy ProxyConfig, domainResolver, directResolver string) []SBOutbound {
	directOut := SBOutbound{Type: "direct", Tag: "direct", DomainResolver: directResolver}
	pt := strings.ToUpper(strings.TrimSpace(proxy.Type))
	if pt == "WIREGUARD" || pt == "AMNEZIAWG" {
		return []SBOutbound{
			directOut,
			{Type: "block", Tag: "block"},
		}
	}
	proxyOut := buildProxyOutbound(proxy)
	proxyOut.DomainResolver = domainResolver
	outbounds := []SBOutbound{
		directOut,
		{Type: "block", Tag: "block"},
		proxyOut,
	}
	return outbounds
}

// directDomainResolverTag называет сервер, которым "direct" резолвит имя, когда
// его просят дозвониться по имени.
//
// Нужен только под FakeIP, и там это не предпочтение, а разница между живым
// прямым путём и никаким. FakeIP подменяет адрес назначения ИМЕНЕМ ещё до
// правил, поэтому каждый прямой дозвон становится дозвоном по имени; без
// резолвера на аутбаунде ядро резолвит его обходом DNS-правил, где его первым
// ловит catch-all-правило fakeip, а fakeip-транспорт на внутренний запрос
// ответить не может. Замер на ПК (2026-09-22): десять секунд тишины, затем
// "lookup example.com: context deadline exceeded" для каждого направления вне
// блок-листа. На Android это выученные «прямые» имена: rule-set ведёт их в
// "direct" по имени.
//
// "local", а не туннельный резолвер: это прямой путь. Тот же тег уже резолвит
// адрес самого узла (serverDomainResolverTag), и buildDNS эмитит его в каждой
// ветке туннельного режима.
func directDomainResolverTag(cfg EngineConfig) string {
	if cfg.Mode != ProxyModeTunnel || !cfg.AdaptiveSmart {
		return ""
	}
	return "local"
}

// smartRuleSetActive reports whether buildRoute registers the compiled
// Smart-mode block-list rule-set. buildDNS references that same tag, and a DNS
// rule pointing at an unregistered rule_set fails the start outright — so both
// sides ask this one function instead of repeating the condition and drifting
// apart.
func smartRuleSetActive(cfg EngineConfig) bool {
	return cfg.SmartMode && localSmartSRSUsable(SmartSRSPath(effectiveDataDir(cfg)))
}

// tunnelDNSResolver эмитит серверы, несущие один резолвер через туннель: DoH
// первым, обычный DNS-over-TCP вторым и обёртку "fallback", на которую
// указывают правила.
//
// Раньше это был один сервер DNS-over-TCP, и на ядре 1.14 он перестал отвечать.
// sing-box 1.14 поставил мультиплексор запросов (dns/transport/multiplexer.go)
// перед транспортами tcp, tls и udp: как только фоновая проба решает, что
// резолвер поддерживает переиспользование, все запросы переезжают на одно общее
// долгоживущее соединение, чья проверка живости — `conn != nil`. Через
// прокси-аутбаунд это соединение заклинивает: запросы уходят и не возвращаются
// — ни ответа, ни ошибки, ни строчки «lookup failed», — пока движок не
// остановят.
//
// Транспорт https — единственный удалённый, которого мультиплексор не касается,
// поэтому DoH идёт первым. Нога tcp остаётся, а не удаляется: у резолвера, не
// умеющего DoH, иначе не было бы пути вовсе. Обёртка ограничивает каждую ногу
// таймаутом, так что даже заклинившая нога стоит одного таймаута, а не вечного
// ожидания.
//
// port относится только к ноге tcp. DoH — это HTTPS, ему нужен 443, поэтому
// резолвер, прибитый к нестандартному порту DNS, сохраняет этот порт на ноге
// tcp, пока DoH пробует стандартный и, не преуспев, передаёт ход.
func tunnelDNSResolver(tag, server string, port int, detour string) []SBDNSServer {
	return tunnelDNSResolvers([]tunnelResolver{{tag, server, port}}, nil, detour)
}

type tunnelResolver struct {
	tag    string
	server string
	port   int
}

// tunnelDNSResolvers спрашивает резолверы параллельно, каждый — сперва по DoH,
// потом по TCP, и берёт первый ответ. Последовательная цепочка платила полный
// таймаут мёртвого резолвера на каждом имени, прежде чем дойти до следующего.
//
// backups спрашиваются, только когда резолверы отказали или потратили
// configuredDNSTimeout: ответ живого резолвера из конфига, NXDOMAIN в том
// числе, окончателен, так что имена, известные только ему, резолвятся.
//
// На ПК поверх стоит dnsBreaker, перестающий ждать резолвер, который раз за
// разом молчит. Это свой тип DNS-транспорта, а libbox строит ядро на закрытом
// реестре, — поэтому здесь мёртвый резолвер из конфига стоит секунду на каждое
// имя, которого нет в кэше.
//
// Группа, на которую указывают правила и Final, берёт тег первого резолвера.
func tunnelDNSResolvers(resolvers, backups []tunnelResolver, detour string) []SBDNSServer {
	servers := tunnelDNSLegs(resolvers, detour)
	if len(backups) == 0 {
		servers = tunnelDNSGroup(servers, resolvers, resolvers[0].tag, tunnelDNSTimeout)
		servers[len(servers)-1].throughDetour = detour
		return servers
	}
	servers = append(servers, tunnelDNSLegs(backups, detour)...)
	servers = tunnelDNSGroup(servers, resolvers, configuredDNSGroupTag(resolvers), configuredDNSTimeout)
	servers = tunnelDNSGroup(servers, backups, backupDNSGroupTag, tunnelDNSTimeout)
	return append(servers, SBDNSServer{
		Type:          "fallback",
		Tag:           resolvers[0].tag,
		Servers:       []string{configuredDNSGroupTag(resolvers), backupDNSGroupTag},
		Strategy:      "sequential",
		Timeout:       "6s",
		throughDetour: detour,
	})
}

const (
	tunnelDNSTimeout     = "5s"
	configuredDNSTimeout = "1s"
	backupDNSGroupTag    = "backup"
)

var backupDNSResolvers = []tunnelResolver{{"backup-google", "8.8.8.8", 0}, {"backup-cloudflare", "1.1.1.1", 0}}

func configuredDNSGroupTag(resolvers []tunnelResolver) string {
	return resolvers[0].tag + "-cfg"
}

func tunnelDNSLegs(resolvers []tunnelResolver, detour string) []SBDNSServer {
	servers := make([]SBDNSServer, 0, 2*len(resolvers))
	for _, r := range resolvers {
		servers = append(servers,
			SBDNSServer{Type: "https", Tag: r.tag + "-doh", Server: r.server, Detour: detour},
			SBDNSServer{Type: "tcp", Tag: r.tag + "-tcp", Server: r.server, ServerPort: r.port, Detour: detour},
		)
	}
	return servers
}

func tunnelDNSGroup(servers []SBDNSServer, resolvers []tunnelResolver, tag, timeout string) []SBDNSServer {
	if len(resolvers) == 1 {
		r := resolvers[0]
		return append(servers, SBDNSServer{
			Type:     "fallback",
			Tag:      tag,
			Servers:  []string{r.tag + "-doh", r.tag + "-tcp"},
			Strategy: "sequential",
			Timeout:  timeout,
		})
	}
	members := make([]string, 0, len(resolvers))
	for _, r := range resolvers {
		servers = append(servers, SBDNSServer{
			Type:     "fallback",
			Tag:      r.tag + "-seq",
			Servers:  []string{r.tag + "-doh", r.tag + "-tcp"},
			Strategy: "sequential",
			Timeout:  timeout,
		})
		members = append(members, r.tag+"-seq")
	}
	return append(servers, SBDNSServer{
		Type:     "fallback",
		Tag:      tag,
		Servers:  members,
		Strategy: "parallel",
		Timeout:  timeout,
	})
}

// tunnelDNSPlan называет резолверы туннеля: из конфига с публичными запасными
// за ними, или одни публичные, когда своих не задано.
func tunnelDNSPlan(cfg EngineConfig) (resolvers, backups []tunnelResolver) {
	for i, raw := range cfg.DNSServers {
		server, port := splitDNSServer(raw)
		if server == "" {
			continue
		}
		resolvers = append(resolvers, tunnelResolver{fmt.Sprintf("custom-%d", i+1), server, port})
	}
	if len(resolvers) == 0 {
		return []tunnelResolver{{"google", "8.8.8.8", 0}, {"cloudflare", "1.1.1.1", 0}}, nil
	}
	return resolvers, backupDNSFor(resolvers)
}

// backupDNSFor возвращает публичные резолверы, которых ещё нет среди заданных.
func backupDNSFor(resolvers []tunnelResolver) []tunnelResolver {
	var backups []tunnelResolver
	for _, b := range backupDNSResolvers {
		configured := false
		for _, r := range resolvers {
			if r.server == b.server {
				configured = true
				break
			}
		}
		if !configured {
			backups = append(backups, b)
		}
	}
	return backups
}

const (
	fakeIPTag        = "fakeip"
	fakeIPInet4Range = "198.18.0.0/15"
	fakeIPInet6Range = "fc00::/18"
)

// osConnectivityProbeDomains — проверки связности самой системы. Им фейковый
// адрес давать нельзя: проба существует ровно затем, чтобы ответить «есть ли
// рабочий путь», а фейковый адрес заставляет её отвечать «да» всегда.
var osConnectivityProbeDomains = []string{
	"connectivitycheck.gstatic.com",
	"connectivitycheck.android.com",
	"clients3.google.com",
	"connect.rom.miui.com",
}

func buildDNS(cfg EngineConfig) *SBDNS {
	if cfg.Mode == ProxyModeTunnel {

		// Every transport resolves through the tunnel, endpoints included.
		// WireGuard/AmneziaWG are emitted as an `endpoint` rather than an
		// outbound, but they carry the same "proxy" tag and
		// OutboundManager.Outbound() falls back to the endpoint registry
		// (adapter/outbound/manager.go), so the detour resolves normally.
		//
		// An empty detour is NOT "follow the route rules" — sing-box builds
		// such a server with the default dialer (common/dialer/dialer.go:
		// `if Detour != "" { NewDetour } else { NewDefault }`), a plain
		// protected socket on the underlying network. That sent every lookup
		// on a WireGuard profile in the clear to 8.8.8.8 past the tunnel, so
		// on a censored network DNS was answered by the very resolver the
		// tunnel exists to avoid.
		detour := "proxy"

		// Каждый резолвер ниже tunnelDNSResolvers эмитит ногой DoH, ногой
		// DNS-over-TCP и обёрткой fallback, на которую указывают правила. Прежде
		// чем менять форму, прочитать комментарий tunnelDNSResolver: голый tcp —
		// то, что замолчало на ядре 1.14. Серверов type: tls здесь нет по той же
		// причине — это тот же мультиплексируемый транспорт.
		resolvers, backups := tunnelDNSPlan(cfg)
		servers := tunnelDNSResolvers(resolvers, backups, detour)
		servers = append(servers, SBDNSServer{Type: "local", Tag: "local"})

		dns := newSBDNS(servers)

		// IPv4-only by default — Android's per-app UID matching is happier
		// with deterministic v4 resolutions, and the old behaviour locked
		// us out of v6 anyway. The toggle is opt-in; when on, sing-box
		// answers both A and AAAA and lets the kernel pick.
		if cfg.IPv6 {
			dns.Strategy = "prefer_ipv4"
		} else {
			dns.Strategy = "ipv4_only"
		}

		if detour != "" && cfg.Proxy.IP != "" && net.ParseIP(cfg.Proxy.IP) == nil {
			dns.Rules = append(dns.Rules, SBDNSRule{
				Domain: []string{cfg.Proxy.IP},
				Server: "local",
			})
		}

		// Ad-block: refuse DNS for ad/tracker domains so the app never even
		// opens the connection. References the rule_set tags defined on the
		// route (buildRoute). Non-fatal if a list fails to load.
		// Android connectivity / Private-DNS validation hosts are exempt —
		// blocking them makes the OS mark the VPN as "no internet".
		// YouTube / video CDN / ad-delivery hosts must resolve even when ad lists
		// flag them — route rules pick proxy vs direct.
		if cfg.AdBlock && adBlockSupported {
			if tag := firstUpstreamDNSTag(servers); tag != "" {
				dns.Rules = append(dns.Rules, SBDNSRule{
					Domain: adBlockConnectivityBypassDomains,
					Server: tag,
				})
				// YouTube / video CDN hosts often appear in ad SRS lists.
				// Always let them resolve — route rules pick proxy vs direct.
				dns.Rules = append(dns.Rules, SBDNSRule{
					Domain:       youTubeCoreDomains,
					DomainSuffix: youTubeDNSBypassSuffixes(),
					Server:       tag,
				})
				if len(adBlockFalsePositiveBypassDomains) > 0 {
					dns.Rules = append(dns.Rules, SBDNSRule{
						Domain: adBlockFalsePositiveBypassDomains,
						Server: tag,
					})
				}
				if len(cfg.AdBlockBypassDomains) > 0 {
					dns.Rules = append(dns.Rules, SBDNSRule{
						DomainSuffix: cfg.AdBlockBypassDomains,
						Server:       tag,
					})
				}
			}
			dns.Rules = append(dns.Rules, SBDNSRule{
				Domain:       extraAdDeliveryDomains,
				DomainSuffix: adDeliveryRejectSuffixes(),
				Action:       "reject",
			})
			if tags := availableAdBlockRuleSetTags(effectiveDataDir(cfg)); len(tags) > 0 {
				dns.Rules = append(dns.Rules, SBDNSRule{
					RuleSet: tags,
					Action:  "reject",
				})
			}
		}

		// Smart mode: the traffic split is buildRoute's Final="direct" —
		// everything outside the block-list leaves from the user's real
		// address. DNS was meant to mirror that: GeoDNS services (Battle.net,
		// Akamai, game CDNs) answer for the exit node's region while the game
		// connects directly, and that mismatch is what produces the high ping,
		// the launcher's "VPN detected", and the mid-session drops.
		//
		// Mirroring it fully means defaulting DNS to the system resolver
		// ("local") so an unblocked lookup resolves from wherever the traffic
		// actually leaves. That needs sing-box's PlatformInterface —
		// specifically LocalDNSTransport, which routes the query through the
		// platform's own resolver (on Android, netd). This app does not
		// implement it: BoxModule.kt's localDNSTransport() returns null, so
		// sing-box falls back to its built-in local transport, which reads
		// /etc/resolv.conf — a file Android does not guarantee exists — and,
		// missing that, targets 127.0.0.1:53. Setting dns.Final = "local"
		// without LocalDNSTransport would then fail every lookup outside the
		// block-list on any device without that file, which is worse than the
		// GeoDNS mismatch this was meant to fix. So dns.Final is deliberately
		// left unset below: the split stays structural (the block-list rule
		// still exists and still points at the tunnel resolver) but inert for
		// everything else, which falls through to sing-box's own default
		// (servers[0], the tunnel-detour resolver) exactly as it did before
		// this rule was added. Revisit once LocalDNSTransport is implemented.
		//
		// Blocked domains keep resolving through the tunnel — a local answer
		// for a censored domain is a poisoned answer.
		//
		// Endpoint transports (WireGuard/AmneziaWG) run with detour==""; their
		// lookups already follow the route rules, so there is nothing to split
		// and no tunnel-side server tag to point at.
		if detour != "" && smartRuleSetActive(cfg) {
			if tunnelTag := firstUpstreamDNSTag(servers); tunnelTag != "" {
				dns.Rules = append(dns.Rules, SBDNSRule{
					RuleSet: []string{smartRuleSetTag},
					Server:  tunnelTag,
				})
			}
		}

		if cfg.AdaptiveSmart {
			// Проверки связности системы обязаны получать правду — раньше FakeIP,
			// иначе их заберёт он.
			dns.Rules = append(dns.Rules, SBDNSRule{
				DomainSuffix: append([]string(nil), osConnectivityProbeDomains...),
				Server:       "local",
			})
			// FakeIP последним: всё, что нужно было забрать, уже забрано выше, а
			// остаётся трафик, чьё имя мы и хотим донести до маршрутизатора.
			// Ограничен A и AAAA — подменить фейковым ответом можно только их.
			fake := SBDNSServer{
				Type:       "fakeip",
				Tag:        fakeIPTag,
				Inet4Range: fakeIPInet4Range,
			}
			if cfg.IPv6 {
				fake.Inet6Range = fakeIPInet6Range
			}
			dns.Servers = append(dns.Servers, fake)
			dns.Rules = append(dns.Rules, SBDNSRule{
				QueryType: []string{"A", "AAAA"},
				Server:    fakeIPTag,
			})
		}

		// Без final ядро берёт первый зарегистрированный сервер — голую ногу
		// DoH, и резолвер без DoH (а таков DNS из конфига AWG вроде 100.64.0.1)
		// никогда не доходит до своей ноги TCP. Сервер local на Android пуст
		// (см. Smart выше), поэтому final — обёртка туннеля в любом режиме.
		dns.Final = firstUpstreamDNSTag(servers)

		return dns
	}

	// proxy mode: прямой UDP DNS без detour.
	// Роутинг DNS через proxy-outbound создаёт circular dependency:
	// DNS нужен для резолва трафика → DNS идёт через proxy → proxy нужно соединение → ...
	// В proxy-режиме DNS-leaks несущественны (приложения используют системный прокси).
	servers := []SBDNSServer{}
	if len(cfg.DNSServers) > 0 {
		for i, raw := range cfg.DNSServers {
			server, port := splitDNSServer(raw)
			if server == "" {
				continue
			}
			servers = append(servers, SBDNSServer{
				Type:       "udp",
				Tag:        fmt.Sprintf("custom-%d", i+1),
				Server:     server,
				ServerPort: port,
			})
		}
		servers = append(servers, SBDNSServer{Type: "local", Tag: "local"})
	} else {
		servers = []SBDNSServer{
			{Type: "udp", Tag: "google", Server: "8.8.8.8"},
			{Type: "udp", Tag: "cloudflare", Server: "1.1.1.1"},
			{Type: "local", Tag: "local"},
		}
	}

	return newSBDNS(servers)
}

func splitDNSServer(raw string) (string, int) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0
	}
	if host, portStr, err := net.SplitHostPort(s); err == nil {
		if n, err := strconv.Atoi(portStr); err == nil && n > 0 {
			return host, n
		}
		return host, 0
	}
	if strings.Count(s, ":") == 1 {
		parts := strings.SplitN(s, ":", 2)
		if len(parts) == 2 {
			host := strings.TrimSpace(parts[0])
			if host != "" {
				if n, err := strconv.Atoi(strings.TrimSpace(parts[1])); err == nil && n > 0 {
					return host, n
				}
			}
		}
	}
	return s, 0
}

// firstUpstreamDNSTag returns the tag of the first non-local resolver in a
// tunnel-mode DNS server list. Used to route ad-block bypass domains through
// a real upstream before the reject rule fires.
// firstUpstreamDNSTag называет сервер, на который указывают правила,
// отправляющие домен «вверх по течению». Обёртка fallback предпочитается её
// ногам: нога — это один транспорт из двух, и правило, указавшее на неё,
// потеряло бы второй. Откат на первый нелокальный сервер сохранён для
// конфигураций, где обёртки нет вовсе.
//
// Обёртка, несущая детур, — верхняя: внутренние группы (параллельная из
// конфига, запасная) — тоже fallback, но правило, указавшее на них, потеряло бы
// остальные. Поэтому первой ищется она, и только потом любая fallback.
func firstUpstreamDNSTag(servers []SBDNSServer) string {
	for _, s := range servers {
		if s.throughDetour != "" && s.Tag != "" {
			return s.Tag
		}
	}
	for _, s := range servers {
		if s.Type == "fallback" && s.Tag != "" {
			return s.Tag
		}
	}
	for _, s := range servers {
		if s.Type != "local" && s.Tag != "" {
			return s.Tag
		}
	}
	return ""
}

// lanBypassCIDRs returns RFC1918/link-local/multicast ranges for the BypassLAN
// route rule, with 172.19.0.0/16 carved out of 172.16.0.0/12. The engine TUN
// interface sits at 172.19.0.1 (desktop /30, mobile /29) and libbox hands
// Android 172.19.0.2 as the in-tunnel DNS address — if that /16 were treated as
// LAN bypass, DNS hijack breaks and the VPN shows zero traffic.
func lanBypassCIDRs() []string {
	return []string{
		"10.0.0.0/8",
		// 172.16.0.0/12 minus 172.19.0.0/16
		"172.16.0.0/15",
		"172.18.0.0/16",
		"172.20.0.0/14",
		"172.24.0.0/13",
		"192.168.0.0/16",
		"169.254.0.0/16", // link-local v4
		"224.0.0.0/4",    // multicast v4
		"255.255.255.255/32",
		"fc00::/7",  // ULA
		"fe80::/10", // link-local v6
		"ff00::/8",  // multicast v6
	}
}

// lanBypassContainsIP reports whether ip falls into any lanBypassCIDRs range.
func lanBypassContainsIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, cidr := range lanBypassCIDRs() {
		_, n, err := net.ParseCIDR(cidr)
		if err != nil {
			continue
		}
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// splitSmartDomains turns a normalised blocked-list (entries from
// blocked_provider.normalizeDomains: lowercase, no scheme, no wildcards)
// into sing-box `domain` (exact) + `domain_suffix` (subdomain match)
// buckets.
//
// Heuristic: treat every base domain as a `domain_suffix` so
// "instagram.com" also catches "x.instagram.com" — that's what users
// expect from an Antizapret-style filter. The cost of the broader match
// is paid by sing-box's hash-trie, which scales to 10k+ entries cheaply.
// Pure-IP entries (rare but present in some Russia lists) go into
// `domain` so they're matched verbatim.
func splitSmartDomains(domains []string) (exact []string, suffix []string) {
	seen := make(map[string]struct{}, len(domains))
	for _, raw := range domains {
		d := strings.ToLower(strings.TrimSpace(raw))
		d = strings.TrimPrefix(d, ".")
		if d == "" {
			continue
		}
		if _, dup := seen[d]; dup {
			continue
		}
		seen[d] = struct{}{}
		if net.ParseIP(d) != nil {
			exact = append(exact, d)
			continue
		}
		// Bare (no leading dot) on purpose: sing-box's matcher treats a
		// dotless suffix as "the domain itself OR any subdomain", with a
		// whole-label boundary ("instagram.com" matches "x.instagram.com"
		// but not "fakeinstagram.com" — see sing/common/domain rootLabel).
		// A dotted suffix (".instagram.com") would match ONLY subdomains,
		// silently sending the bare SNI ("x.com", "youtube.com") to
		// final=direct — dead behind RKN blocks.
		suffix = append(suffix, d)
	}
	return exact, suffix
}

// QuicRejectRule builds the UDP/443 reject that forces a QUIC (HTTP/3) client
// back onto TCP/443 (HTTP/2). Callers pass the same selector as the
// route-to-proxy rule it shadows, so the reject covers only the traffic we
// tunnel (or unsniffed QUIC in Smart/Global backstop).
//
// Why this exists: UDP/443 does not survive every proxy transport reliably
// (VLESS XHTTP xudp, Hysteria2 QUIC-in-QUIC, Android gvisor TUN). A silent
// black hole leaves Cobalt/YouTube TV and Chromium retrying QUIC for 15s per
// CDN host while thumbnails still load over TCP; rejecting with method
// "default" (ICMP port unreachable) makes the client mark h3 broken and fall
// back to HTTP/2 over TCP immediately.
func QuicRejectRule(sel SBRouteRule) SBRouteRule {
	sel.Action = "reject"
	sel.Method = "default"
	sel.Network = []string{"udp"}
	sel.Port = []int{443}
	sel.Outbound = ""
	return sel
}

func buildRoute(cfg EngineConfig) *SBRoute {
	// Smart list source: a compiled local SRS rule-set is preferred (Android;
	// keeps the config ~10 KB instead of ~4.6 MB). Inline SmartBlockedDomains
	// is the fallback and is what desktop still uses.
	smartDataDir := effectiveDataDir(cfg)
	smartSRS := smartRuleSetActive(cfg)

	final := "proxy"
	// Smart mode flips the default: only listed domains hit the proxy,
	// the rest goes direct. When Smart is on but no list is available at all
	// (first connect / fetch pending), keep Global behaviour so the tunnel
	// isn't a no-op.
	if cfg.SmartMode && (smartSRS || len(cfg.SmartBlockedDomains) > 0) {
		final = "direct"
	}
	route := &SBRoute{
		Final:      final,
		AutoDetect: !cfg.IsAndroid && runtime.GOOS != "android",
	}

	if smartSRS {
		route.RuleSet = append(route.RuleSet, buildSmartRuleSet(smartDataDir, smartSRS)...)
	}

	// Ad-block rule-sets (binary SRS): cached-local if present, else remote
	// (sing-box downloads them via the direct outbound). Referenced by tag from
	// the reject rules below and in buildDNS.
	if cfg.AdBlock && adBlockSupported {
		route.RuleSet = append(route.RuleSet, buildAdBlockRuleSets(effectiveDataDir(cfg))...)
	}

	var rules []SBRouteRule

	if cfg.Mode == ProxyModeTunnel {
		if serverIP := net.ParseIP(cfg.Proxy.IP); serverIP != nil {
			cidr := cfg.Proxy.IP + "/32"
			if serverIP.To4() == nil {
				cidr = cfg.Proxy.IP + "/128"
			}
			rules = append(rules, SBRouteRule{
				Action:   "route",
				IPCidr:   []string{cidr},
				Outbound: "direct",
			})
		} else if cfg.Proxy.IP != "" {

			rules = append(rules, SBRouteRule{
				Action:   "route",
				Domain:   []string{cfg.Proxy.IP},
				Outbound: "direct",
			})
		}
	}

	// Bypass-LAN: send RFC1918 / link-local / multicast / broadcast / ULA
	// traffic straight to `direct` so the printer / NAS / router admin /
	// mDNS still reachable while the VPN is up. Runs BEFORE sniff because
	// it's a pure IP/CIDR rule — no Host/SNI knowledge required.
	// The engine TUN prefix (172.19.0.0/16) is carved out — see lanBypassCIDRs.
	if cfg.BypassLAN {
		rules = append(rules, SBRouteRule{
			Action:   "route",
			IPCidr:   lanBypassCIDRs(),
			Outbound: "direct",
		})
	}

	rules = append(rules, SBRouteRule{
		Action: "sniff",
	})

	rules = append(rules, SBRouteRule{
		Protocol: []string{"dns"},
		Action:   "hijack-dns",
	})

	// Neutralize DNS-over-TLS (Android "Private DNS"). DoT sniffs as "tls",
	// not "dns", so it skips hijack-dns above; in Smart mode final=direct it
	// then routes to the direct outbound and STALLS — the device probes the
	// advertised in-tunnel DNS IP :853 (no DoT listener → 5s i/o timeout) and
	// public resolvers :853 (~20s). Rejecting port 853 makes DoT fail fast so
	// Android falls back to plaintext DNS on port 53, which IS hijacked. Port
	// matching needs no sniff, so this fires immediately.
	if cfg.Mode == ProxyModeTunnel {
		rules = append(rules, SBRouteRule{
			Port:   []int{853},
			Action: "reject",
		})
	}

	// Ad-block: reject connections to ad/tracker domains. Backstop for the DNS
	// reject in buildDNS — catches hardcoded IPs / DoH that skip our resolver.
	// MUST come after sniff so the rule_set domain matcher sees the host.
	// Android captive-portal / Private-DNS hosts bypass the reject list so the
	// OS doesn't flag the VPN as offline (see adBlockConnectivityBypassDomains).
	if cfg.AdBlock && adBlockSupported {
		// Video CDN is often in ad SRS lists; pin to proxy before reject,
		// rejecting QUIC (UDP/443) first so YouTube players fall back to TCP.
		ytCore := SBRouteRule{
			Domain:       youTubeCoreDomains,
			DomainSuffix: youTubeCoreSuffixes,
			Outbound:     "proxy",
			Action:       "route",
		}
		rules = append(rules, QuicRejectRule(ytCore), ytCore)
		rules = append(rules, SBRouteRule{
			Domain:   adBlockConnectivityBypassDomains,
			Outbound: "direct",
			Action:   "route",
		})
		if len(adBlockFalsePositiveBypassDomains) > 0 {
			rules = append(rules, SBRouteRule{
				Domain:   adBlockFalsePositiveBypassDomains,
				Outbound: final,
				Action:   "route",
			})
		}
		rules = append(rules, SBRouteRule{
			Domain:       extraAdDeliveryDomains,
			DomainSuffix: adDeliveryRejectSuffixes(),
			Action:       "reject",
		})
		if tags := availableAdBlockRuleSetTags(effectiveDataDir(cfg)); len(tags) > 0 {
			rules = append(rules, SBRouteRule{
				RuleSet: tags,
				Action:  "reject",
			})
		}
	}

	// Smart mode: listed domains go through the proxy. MUST come after the
	// sniff rule above so the domain matcher sees a populated host. Everything
	// else falls through to Final=direct.
	//
	// Prefer the compiled SRS rule-set: it carries the same matcher semantics
	// (bare suffix matches the domain itself AND its subdomains) without
	// putting 150k domains in the config.
	if smartSRS {
		rules = append(rules, QuicRejectRule(SBRouteRule{
			RuleSet: []string{smartRuleSetTag},
		}))
		rules = append(rules, SBRouteRule{
			Action:   "route",
			RuleSet:  []string{smartRuleSetTag},
			Outbound: "proxy",
		})
	} else if cfg.SmartMode && len(cfg.SmartBlockedDomains) > 0 {
		exactDomains, domainSuffixes := splitSmartDomains(cfg.SmartBlockedDomains)
		if len(exactDomains)+len(domainSuffixes) > 0 {
			smartRule := SBRouteRule{
				Action:       "route",
				Domain:       exactDomains,
				DomainSuffix: domainSuffixes,
				Outbound:     "proxy",
			}
			rules = append(rules, QuicRejectRule(smartRule), smartRule)
		}
	}

	// Smart mode: tunnel the IP-only blocked ranges. These carry no domain and
	// no SNI, so neither the rule-set above nor the domain-suffix fallback can
	// match them — an ip_cidr rule on the destination is the only way to pull
	// the native Telegram client through the proxy. Sits after the domain rules
	// and before the self-direct bypass, so the tunnel's own endpoint stays
	// direct even if it ever shared a range with one of these.
	if cfg.SmartMode && len(cfg.SmartBlockedCIDRs) > 0 {
		rules = append(rules, SBRouteRule{
			Action:   "route",
			IPCidr:   append([]string(nil), cfg.SmartBlockedCIDRs...),
			Outbound: "proxy",
		})
	}

	isEndpointProtocol := strings.EqualFold(strings.TrimSpace(cfg.Proxy.Type), "wireguard") ||
		strings.EqualFold(strings.TrimSpace(cfg.Proxy.Type), "amneziawg")
	if cfg.Mode == ProxyModeTunnel && !isEndpointProtocol {
		// Probe domains must go through the proxy outbound, even when issued
		// from the app's own process. Without this, the self-direct rule below
		// would route the post-start HTTP probe out via direct, masking a broken
		// SS/VLESS/VMESS tunnel as healthy.
		if len(tunnelProbeDomains) > 0 {
			rules = append(rules, SBRouteRule{
				Action:   "route",
				Domain:   append([]string(nil), tunnelProbeDomains...),
				Outbound: "proxy",
			})
		}
		if exe, err := os.Executable(); err == nil {
			if base := filepath.Base(exe); base != "" && base != "." {
				rx := `(?i)(^|[\\/])` + regexp.QuoteMeta(base) + `$`
				rules = append(rules, SBRouteRule{
					Action:           "route",
					ProcessPathRegex: []string{rx},
					Outbound:         "direct",
				})
			}
		}
	}

	if rx := appWhitelistPathRegexes(cfg.AppWhitelist); len(rx) > 0 {
		rules = append(rules, SBRouteRule{
			Action:           "route",
			ProcessPathRegex: rx,
			Outbound:         "direct",
		})
	}

	if len(cfg.Whitelist) > 0 {
		seen := make(map[string]struct{}, len(cfg.Whitelist))
		var normalized []string
		for _, w := range cfg.Whitelist {
			n := normalizeRule(w)
			if n == "" {
				continue
			}
			if _, ok := seen[n]; ok {
				continue
			}
			seen[n] = struct{}{}
			normalized = append(normalized, n)
		}

		if len(normalized) > 0 {
			ordered := append([]string(nil), normalized...)
			sort.SliceStable(ordered, func(i, j int) bool {
				di := strings.Count(ordered[i], ".")
				dj := strings.Count(ordered[j], ".")
				if di != dj {
					return di > dj
				}
				if len(ordered[i]) != len(ordered[j]) {
					return len(ordered[i]) > len(ordered[j])
				}
				return ordered[i] < ordered[j]
			})

			isWhitelisted := func(host string, all []string) bool {
				matchCount := 0
				for _, rule := range all {
					if host == rule || strings.HasSuffix(host, "."+rule) {
						matchCount++
					}
				}
				return matchCount > 0 && matchCount%2 == 1
			}

			for _, suffix := range ordered {
				outbound := "proxy"
				if isWhitelisted(suffix, normalized) {
					outbound = "direct"
				}
				rules = append(rules, SBRouteRule{
					Action:       "route",
					DomainSuffix: []string{suffix},
					Outbound:     outbound,
				})
			}
		}
	}

	route.Rules = rules
	return route
}

func getFreeLocalPort(defaultPort int) int {
	if defaultPort > 0 {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", defaultPort))
		if err == nil {
			ln.Close()
			return defaultPort
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 14081
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func splitHostPort(addr, defaultHost string, defaultPort int) (string, int) {
	if addr == "" {
		return defaultHost, defaultPort
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return defaultHost, defaultPort
	}
	port := defaultPort
	if n, err := net.LookupPort("tcp", portStr); err == nil {
		port = n
	}
	return host, port
}

var pingTCPProbe = PingProxy

func PingProxy(ip string, port int) (latencyMs int64, reachable bool, reason string) {
	start := time.Now()
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", ip, port), 5*time.Second)
	elapsed := time.Since(start)
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}
	conn.Close()
	return elapsed.Milliseconds(), true, ""
}

func PingHysteria2QUIC(ip string, port int, opts Hysteria2QUICOptions) (latencyMs int64, reachable bool, reason, checkType string) {
	latency, ok, r := quicHandshakeProbe(ip, port, opts)
	if ok {
		return latency, true, "", "quic_handshake"
	}

	tcpLat, tcpOK, tcpR := pingTCPProbe(ip, port)
	if tcpOK {
		return tcpLat, true, "", "tcp_fallback"
	}
	if r == "" {
		r = tcpR
	}
	return 0, false, r, "quic_handshake"
}

func PingProxyUDP(ip string, port int) (latencyMs int64, reachable bool, reason string) {
	addr := net.JoinHostPort(ip, fmt.Sprintf("%d", port))
	conn, err := net.DialTimeout("udp", addr, 3*time.Second)
	if err != nil {
		return 0, false, pingReasonFromError(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(1 * time.Second))
	start := time.Now()
	_, _ = conn.Write([]byte{0x00})
	buf := make([]byte, 1)
	_, readErr := conn.Read(buf)
	elapsed := time.Since(start)
	if readErr != nil {
		if ne, ok := readErr.(net.Error); ok && ne.Timeout() {
			return -1, true, ""
		}
		msg := strings.ToLower(readErr.Error())
		if strings.Contains(msg, "refused") {
			return 0, false, "connection_refused"
		}
		return -1, true, ""
	}

	return elapsed.Milliseconds(), true, ""
}

// PingWireGuard probes a WireGuard / AmneziaWG endpoint for latency. Those
// transports are UDP-only and silently drop any packet that isn't a valid
// handshake, so neither a TCP connect nor a raw UDP byte yields an RTT (the UDP
// probe can only confirm the host didn't actively refuse). An ICMP echo to the
// host measures the real network round-trip independent of the VPN transport;
// only when ICMP is blocked do we fall back to the UDP liveness probe (which
// returns -1ms → shown as "—").
func PingWireGuard(ip string, port int) (latencyMs int64, reachable bool, reason string) {
	if ms, ok := pingICMPHost(ip, ""); ok {
		return ms, true, ""
	}
	return PingProxyUDP(ip, port)
}

func pingReasonFromError(err error) string {
	if err == nil {
		return ""
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return "timeout"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		msg := strings.ToLower(opErr.Err.Error())
		switch {
		case strings.Contains(msg, "refused"):
			return "connection_refused"
		case strings.Contains(msg, "unreachable"):
			return "network_unreachable"
		case strings.Contains(msg, "no route"):
			return "no_route_to_host"
		case strings.Contains(msg, "i/o timeout"):
			return "timeout"
		}
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "refused"):
		return "connection_refused"
	case strings.Contains(msg, "unreachable"):
		return "network_unreachable"
	case strings.Contains(msg, "no route"):
		return "no_route_to_host"
	case strings.Contains(msg, "timeout"):
		return "timeout"
	case strings.Contains(msg, "forcibly closed"):
		return "connection_closed"
	}
	return "probe_error"
}

