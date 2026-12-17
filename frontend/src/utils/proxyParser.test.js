import assert from "node:assert/strict";
import test from "node:test";
import { countryFromProxyName, isRoutingDeepLink, mergeImportedProxies, mergeSubscriptionRefreshCountries, parseProxies } from "./proxyParser.js";

test("routing links are recognized from the queue and from pasted URLs", () => {
    assert.equal(isRoutingDeepLink({ kind: "routing", payload: "resultv://routing/onadd/abc" }), true);
    assert.equal(isRoutingDeepLink({ payload: "resultv://routing/onadd/abc" }), true);
    assert.equal(isRoutingDeepLink({ payload: "RESULTV:/ROUTING/ADD/abc" }), true);
    assert.equal(isRoutingDeepLink({ payload: "resultv:routing/abc" }), true);
    assert.equal(isRoutingDeepLink({ kind: "subscription", payload: "https://example.org/routing/default" }), false);
    assert.equal(isRoutingDeepLink({ payload: "resultv://rvsub/abc" }), false);
});

test("importing or reimporting a subscription keeps other subscriptions and their AUTO members", () => {
    const ownURL = "https://own.example/sub";
    const newURL = "https://other.example/sub";
    const member = { ip: "192.0.2.10", port: 443, type: "VLESS" };
    const own = [
        { id: "own-auto", ip: "", port: 0, type: "AUTO", extra: { members: ["own-member"] }, subscriptionUrl: ownURL },
        { id: "own-member", ...member, subscriptionUrl: ownURL },
    ];
    const manual = { id: "manual", ...member };
    const imported = [
        { id: "new-auto", ip: "", port: 0, type: "AUTO", extra: { members: ["new-member"] }, subscriptionUrl: newURL },
        { id: "new-member", ...member, subscriptionUrl: newURL },
    ];
    const stale = { id: "old-server", ip: "192.0.2.11", port: 443, type: "VLESS", subscriptionUrl: newURL };

    assert.deepEqual(mergeImportedProxies([...own, manual], imported), [...own, manual, ...imported]);
    assert.deepEqual(mergeImportedProxies([...own, manual, stale], imported), [...own, manual, ...imported]);
});

test("importing a manual VPN server preserves matching subscription entries", () => {
    const manual = { id: "manual", ip: "192.0.2.10", port: 443, type: "VLESS" };
    const subscriber = { ...manual, id: "subscriber", subscriptionUrl: "https://own.example/sub" };
    const replacement = { ...manual, id: "replacement" };
    assert.deepEqual(mergeImportedProxies([manual, subscriber], [replacement]), [subscriber, replacement]);
});

test("refresh keeps distinct IDs for servers that share an endpoint", () => {
    const subscriptionUrl = "https://other.example/sub";
    const endpoint = { ip: "192.0.2.10", port: 443, type: "VLESS", subscriptionUrl };
    const first = { ...endpoint, id: "old-a", name: "Германия | №1" };
    const second = { ...endpoint, id: "old-b", name: "Германия | №2" };
    const updated = [{ ...second, id: "new-b" }, { ...first, id: "new-a" }];

    assert.deepEqual(
        mergeSubscriptionRefreshCountries([first, second], updated, subscriptionUrl).map((p) => p.id),
        ["old-b", "old-a"],
    );
    assert.deepEqual(
        mergeSubscriptionRefreshCountries([first, { ...second, id: first.id }], updated, subscriptionUrl).map((p) => p.id),
        ["old-a", "new-a"],
    );
});

test("imports an authenticated SOCKS5 URL alongside a bare proxy address", () => {
    const proxies = parseProxies("socks5://test%40user:p%3Aa%25ss@192.0.2.10:8000\n192.0.2.11:3128");

    assert.deepEqual(proxies, [
        {
            ip: "192.0.2.10",
            port: 8000,
            username: "test@user",
            password: "p:a%ss",
            type: "SOCKS5",
            name: "192.0.2.10:8000",
        },
        {
            ip: "192.0.2.11",
            port: 3128,
            username: "",
            password: "",
            type: "HTTP",
            name: "192.0.2.11:3128",
        },
    ]);
});

test("imports an unauthenticated SOCKS5 URL with an IPv6 host", () => {
    assert.deepEqual(parseProxies("SOCKS5://[2001:db8::1]:1080"), [{
        ip: "2001:db8::1",
        port: 1080,
        username: "",
        password: "",
        type: "SOCKS5",
        name: "[2001:db8::1]:1080",
    }]);
});

test("skips SOCKS5 URLs with invalid credentials or ports", () => {
    assert.deepEqual(parseProxies([
        "socks5://test:%ZZ@192.0.2.10:8000",
        "socks5://192.0.2.10:0",
        "socks5://192.0.2.10:65536",
        "socks5://192.0.2.10:",
    ].join("\n")), []);
});

test("detects country codes from leading flag emoji and falls back to country names", () => {
    // Leading flag emoji wins over text
    assert.equal(countryFromProxyName("🇩🇪 Нидерланды (Hysteria)"), "de");

    // Russian & English country names without flag emojis (e.g. RU relay subscriptions)
    assert.equal(countryFromProxyName("Нидерланды (Hysteria)"), "nl");
    assert.equal(countryFromProxyName("Германия (Hysteria)"), "de");
    assert.equal(countryFromProxyName("Финляндия (Hysteria)"), "fi");
    assert.equal(countryFromProxyName("Швеция (Hysteria)"), "se");
    assert.equal(countryFromProxyName("Австрия (Hysteria)"), "at");
    assert.equal(countryFromProxyName("США (Hysteria)"), "us");
    assert.equal(countryFromProxyName("Япония (Hysteria)"), "jp");
    assert.equal(countryFromProxyName("Польша-1"), "pl");
    assert.equal(countryFromProxyName("United States - New York"), "us");
    assert.equal(countryFromProxyName("United Kingdom (London)"), "gb");
    assert.equal(countryFromProxyName("South Korea #2"), "kr");
    assert.equal(countryFromProxyName("North Korea"), "kp");
    assert.equal(countryFromProxyName("Соединённые Штаты"), "us");
    assert.equal(countryFromProxyName("Türkiye Istanbul"), "tr");
    assert.equal(countryFromProxyName("No. 1 Germany"), "de");

    // Prepositions/relay qualifiers do not hijack the country
    assert.equal(countryFromProxyName("Для России — Германия"), "de");
    assert.equal(countryFromProxyName("Для РФ — Нидерланды"), "nl");
    assert.equal(countryFromProxyName("Нидерланды (через РФ)"), "nl");
    assert.equal(countryFromProxyName("Via Russia - Finland"), "fi");
    assert.equal(countryFromProxyName("For Russia | Fast"), "");
    assert.equal(countryFromProxyName("Обход белых списков РФ"), "");

    // Non-country names stay empty so GeoIP takes over
    assert.equal(countryFromProxyName("Hysteria2"), "");
    assert.equal(countryFromProxyName("impVPN Auto"), "");
    assert.equal(countryFromProxyName("Белые списки"), "");
    assert.equal(countryFromProxyName("192.0.2.1:443"), "");
});

test("parses Hysteria2 URIs with user:pass, percent-encoding, pinSHA256, bandwidth, and aliases", () => {
    const uri =
        "hysteria2://alice%40mail:p%2B%2Fss@hy2.example.com:8443/?" +
        "obfs=Salamander&obfs_password=mask99&peer=edge.example.com&allowInsecure=1&" +
        "upmbps=40&down_mbps=150Mbps&hop_interval=3s&" +
        "pinSHA256=AA:BB:CC:DD#My%20Hy2";
    const [p] = parseProxies(uri);
    assert.equal(p.type, "HYSTERIA2");
    assert.equal(p.ip, "hy2.example.com");
    assert.equal(p.port, 8443);
    assert.equal(p.password, "alice@mail:p+/ss");
    assert.equal(p.name, "My Hy2");
    assert.equal(p.extra.password, "alice@mail:p+/ss");
    assert.equal(p.extra.sni, "edge.example.com");
    assert.equal(p.extra.insecure, true);
    assert.equal(p.extra.obfs_type, "salamander");
    assert.equal(p.extra.obfs_password, "mask99");
    assert.equal(p.extra.up_mbps, 40);
    assert.equal(p.extra.down_mbps, 150);
    assert.equal(p.extra.hop_interval, "3s");
    assert.equal(p.extra.pinnedPeerCertSha256, "AA:BB:CC:DD");
});

test("parses Hysteria2 URIs with omitted port, port 80, obfs=none, authority port range, and IPv6", () => {
    const [defPort] = parseProxies("hy2://secret@hy2.example.com/?obfs=none#Def443");
    assert.equal(defPort.port, 443);
    assert.equal(defPort.extra.obfs_type, "");
    assert.equal(defPort.extra.obfs_password, "");

    const [port80] = parseProxies("hy2://secret@hy2.example.com:80/#Port80");
    assert.equal(port80.port, 80);

    const [hop] = parseProxies("hy2://secret@203.0.113.9:20000-50000?sni=hop.example.com#Hop");
    assert.equal(hop.ip, "203.0.113.9");
    assert.equal(hop.port, 20000);
    assert.equal(hop.extra.mport, "20000-50000");

    const [v6] = parseProxies("hy2://user:pw@[2001:db8::1]:443,24000-24031/?sni=v6.example.com#V6");
    assert.equal(v6.ip, "2001:db8::1");
    assert.equal(v6.port, 443);
    assert.equal(v6.extra.mport, "443,24000-24031");
    assert.equal(v6.extra.password, "user:pw");
});

test("parses VLESS URIs with aliases, insecure, pinSHA256, anti-DPI knobs, port 80/default 443, and IPv6", () => {
    const uri =
        "vless://af815621-b245-4149-89da-dd184cfc4b3d@[2001:db8::2]?" +
        "network=xhttp&security=tls&serverName=edge.example.com&client-fingerprint=chrome_pq_psk&" +
        "allowInsecure=1&pinSHA256=deadbeef&spx=%2F&fragment=1&fragment_fallback_delay=300ms&" +
        "record_fragment=1&disable_sni=0&spoof=fake.example.org&spoof_method=wrong-sequence&" +
        "packetEncoding=xudp&ech=cloudflare-ech.com#VLESS%20V6";
    const [p] = parseProxies(uri);
    assert.equal(p.type, "VLESS");
    assert.equal(p.ip, "2001:db8::2");
    assert.equal(p.port, 443);
    assert.equal(p.name, "VLESS V6");
    assert.equal(p.extra.network, "xhttp");
    assert.equal(p.extra.security, "tls");
    assert.equal(p.extra.sni, "edge.example.com");
    assert.equal(p.extra.fp, "chrome_pq_psk");
    assert.equal(p.extra.insecure, true);
    assert.equal(p.extra.pinnedPeerCertSha256, "deadbeef");
    assert.equal(p.extra.spx, "/");
    assert.equal(p.extra.fragment, true);
    assert.equal(p.extra.fragment_fallback_delay, "300ms");
    assert.equal(p.extra.record_fragment, true);
    assert.equal(p.extra.disable_sni, false);
    assert.equal(p.extra.spoof, "fake.example.org");
    assert.equal(p.extra.spoof_method, "wrong-sequence");
    assert.equal(p.extra.packet_encoding, "xudp");
    assert.equal(p.extra.ech, "cloudflare-ech.com");

    const [p80] = parseProxies("vless://uuid@example.com:80?type=ws&security=none#Port80");
    assert.equal(p80.port, 80);
});

test("parses Trojan URIs with percent-encoded password, pinSHA256, default 443, and IPv6", () => {
    const [p] = parseProxies(
        "trojan://p%40ss%3A1@[2001:db8::3]?network=grpc&serviceName=tr&pcs=cafebabe&client-fingerprint=chrome_pq&fragment=1#Trojan%20V6",
    );
    assert.equal(p.type, "TROJAN");
    assert.equal(p.ip, "2001:db8::3");
    assert.equal(p.port, 443);
    assert.equal(p.password, "p@ss:1");
    assert.equal(p.extra.network, "grpc");
    assert.equal(p.extra.serviceName, "tr");
    assert.equal(p.extra.pinnedPeerCertSha256, "cafebabe");
    assert.equal(p.extra.fp, "chrome_pq");
    assert.equal(p.extra.fragment, true);
});
