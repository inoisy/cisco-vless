// Package singbox превращает ссылку vless:// в конфиг sing-box: tun, трафик
// через VLESS, по настройке российские сайты — напрямую.
package singbox

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// TunName — имя tun sing-box по ОС. Linux: закрепляем, иначе после рестарта
// sing-box берёт первый свободный tunN, а на имена завязан фаервол хоста
// (tun1 — cisco). Windows: по имени фильтруем свои адаптеры при поиске
// физического default. macOS: utunN выдаёт система.
func TunName(goos string) string {
	switch goos {
	case "linux":
		return "tun0"
	case "windows":
		return "cvpn-vless"
	}
	return ""
}

// Options.RUDirect: российские сайты идут напрямую, с адреса провайдера —
// маркетплейсы, банки и Метрика режут или проверяют зарубежные IP. Домены — по зонам, остальное
// (CDN на .com, vk.com) — по geoip. DNS для зон — Яндекс напрямую, чтобы CDN
// отдавал российские узлы.
var ruSuffixes = []string{"ru", "su", "xn--p1ai", "xn--p1acf", "moscow", "xn--80adxhks"}

// Options — всё, кроме ссылок, из чего собирается конфиг.
type Options struct {
	// Exclude — адреса в обход туннеля (шлюз Cisco, публичные DNS провайдера);
	// без маски считаются /32.
	Exclude []string
	GOOS    string
	// RUDirect — российские сайты напрямую.
	RUDirect bool
	// GeoIP — путь к локальному geoip-ru.srs (см. EnsureGeoIP), нужен при
	// RUDirect; пустой — российские IP без правила, напрямую идут только зоны.
	GeoIP string
	// ProxyDomains — имена хостов, которые идут через VLESS вопреки RUDirect.
	ProxyDomains []string
	// ClashAPI — адрес clash API (127.0.0.1:порт) и его секрет: через него
	// служба переключает свои серверы и резерв. Пустой — без API.
	ClashAPI    string
	ClashSecret string
	// ProbeAddr — вход для проверок службы: имя пользователя — группа (main
	// или reserve), пароль — ClashSecret. Только при резерве.
	ProbeAddr string
	// OnReserve — начать с резерва, а не со своих серверов.
	OnReserve bool
}

var linkRe = regexp.MustCompile(`^vless://([^@]+)@(\[[^\]]+\]|[^:/?#]+):(\d+)/?(?:\?([^#]*))?(?:#.*)?$`)

// Config строит конфиг sing-box. links — одна или несколько ссылок
// (vless://, hysteria2://) через пробел или перевод строки. Одна — outbound
// proxy; несколько — каждая своим outbound, а proxy — группа urltest: sing-box
// сам держит живой сервер с меньшей задержкой и уходит на другой, когда этот
// перестал отвечать (DE напрямую ↔ RU через посредника). Ссылки, которые
// sing-box не поднимет (xhttp), в группе пропускаются.
func Config(links string, o Options) ([]byte, error) {
	outs, err := Outbounds(links)
	if o.OnReserve && err == nil && hasTag(outs, GroupReserve) {
		outs[0].(map[string]any)["default"] = GroupReserve
	}
	if err != nil {
		return nil, err
	}

	tun := map[string]any{
		"type": "tun",
		"tag":  "tun-in",
		// Вне корп-сетей 10/8 и 172.16/12, чтобы не пересекаться с cisco.
		"address":      []string{"198.18.0.1/30"},
		"auto_route":   true,
		"strict_route": false,
		"stack":        "system",
	}
	if name := TunName(o.GOOS); name != "" {
		tun["interface_name"] = name
	}
	if len(o.Exclude) > 0 {
		ex := make([]string, 0, len(o.Exclude))
		for _, a := range o.Exclude {
			if !strings.Contains(a, "/") {
				a += "/32"
			}
			ex = append(ex, a)
		}
		tun["route_exclude_address"] = ex
	}

	// DNS. На Linux sing-box регистрирует свой tun в systemd-resolved как DNS
	// для всех доменов, поэтому запросы надо перехватить и ответить самому:
	// DoH через VLESS — заодно без подмены ответов провайдером. bootstrap
	// нужен только чтобы резолвить адрес сервера VLESS, если в ссылке домен.
	dns := []any{
		map[string]any{"type": "https", "tag": "remote", "server": "1.1.1.1", "detour": "proxy"},
		map[string]any{"type": "udp", "tag": "bootstrap", "server": "1.1.1.1"},
	}
	dnsRules := []any{}
	rules := []any{
		map[string]any{"action": "sniff"},
		map[string]any{"protocol": "dns", "action": "hijack-dns"},
		map[string]any{"ip_is_private": true, "outbound": "direct"},
	}
	// Раньше зон: иначе правило .ru перехватит хост.
	if len(o.ProxyDomains) > 0 {
		dnsRules = append(dnsRules, map[string]any{"domain": o.ProxyDomains, "server": "remote"})
		rules = append(rules, map[string]any{"domain": o.ProxyDomains, "outbound": "proxy"})
	}
	if o.RUDirect {
		dns = append(dns, map[string]any{"type": "udp", "tag": "ru", "server": "77.88.8.8"})
		dnsRules = append(dnsRules, map[string]any{"domain_suffix": ruSuffixes, "server": "ru"})
		rules = append(rules, map[string]any{"domain_suffix": ruSuffixes, "outbound": "direct"})
	}
	cfg := map[string]any{
		"log": map[string]any{"level": "warn"},
		"dns": map[string]any{
			"servers": dns,
			"rules":   dnsRules,
			"final":   "remote",
		},
		"inbounds":  []any{tun},
		"outbounds": append(outs, map[string]any{"type": "direct", "tag": "direct"}),
		"route": map[string]any{
			"auto_detect_interface": true,
			// Сервер с AAAA в сети без IPv6 иначе теряет секунды на перебор.
			"default_domain_resolver": map[string]any{"server": "bootstrap", "strategy": "prefer_ipv4"},
			"rules":                   rules,
			"final":                   "proxy",
		},
	}
	// Rule-set локальный: удалённый sing-box качает на каждом старте и, не
	// успев за 10 с, падает ("initialize rule-set take too much time" →
	// "start service: context canceled").
	if o.RUDirect && o.GeoIP != "" {
		route := cfg["route"].(map[string]any)
		route["rules"] = append(route["rules"].([]any),
			map[string]any{"rule_set": "geoip-ru", "outbound": "direct"})
		route["rule_set"] = []any{map[string]any{
			"type": "local", "tag": "geoip-ru", "format": "binary", "path": o.GeoIP,
		}}
	}
	if o.ProbeAddr != "" && hasTag(outs, GroupReserve) {
		host, port, err := net.SplitHostPort(o.ProbeAddr)
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(port)
		if err != nil {
			return nil, err
		}
		var users, probeRules []any
		for _, g := range []string{GroupMain, GroupReserve} {
			users = append(users, map[string]any{"username": g, "password": o.ClashSecret})
			probeRules = append(probeRules, map[string]any{"inbound": []string{"probe"}, "auth_user": []string{g}, "outbound": g})
		}
		cfg["inbounds"] = append(cfg["inbounds"].([]any), map[string]any{
			"type": "mixed", "tag": "probe", "listen": host, "listen_port": n, "users": users,
		})
		route := cfg["route"].(map[string]any)
		route["rules"] = append(probeRules, route["rules"].([]any)...)
	}
	if o.ClashAPI != "" {
		cfg["experimental"] = map[string]any{"clash_api": map[string]any{
			"external_controller": o.ClashAPI, "secret": o.ClashSecret,
		}}
	}
	return json.MarshalIndent(cfg, "", "  ")
}

func hasTag(outs []any, tag string) bool {
	for _, o := range outs {
		if m, ok := o.(map[string]any); ok && m["tag"] == tag {
			return true
		}
	}
	return false
}

// vlessOutbound — outbound из ссылки vless://.
func vlessOutbound(link, tag string) (map[string]any, error) {
	m := linkRe.FindStringSubmatch(strings.TrimSpace(link))
	if m == nil {
		return nil, fmt.Errorf("не похоже на ссылку vless://uuid@host:port?...")
	}
	uuid := unesc(m[1])
	host := strings.Trim(m[2], "[]")
	port, err := strconv.Atoi(m[3])
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("плохой порт %q", m[3])
	}
	p := map[string]string{}
	for _, kv := range strings.Split(m[4], "&") {
		if kv == "" {
			continue
		}
		k, v, _ := strings.Cut(kv, "=")
		p[k] = unesc(v)
	}

	switch p["type"] {
	case "", "tcp", "ws":
	default:
		return nil, fmt.Errorf("транспорт %q пока не поддержан, только tcp и ws", p["type"])
	}

	out := map[string]any{
		"type":        "vless",
		"tag":         tag,
		"server":      host,
		"server_port": port,
		"uuid":        uuid,
	}
	if p["flow"] != "" {
		out["flow"] = p["flow"]
	}
	if p["type"] == "ws" {
		out["transport"] = wsTransport(p["path"], p["host"])
	}

	security := p["security"]
	if security == "" {
		security = "none"
	}
	switch security {
	case "reality", "tls":
		tls := map[string]any{"enabled": true}
		if p["sni"] != "" {
			tls["server_name"] = p["sni"]
		}
		if p["fp"] != "" {
			tls["utls"] = map[string]any{"enabled": true, "fingerprint": p["fp"]}
		}
		if security == "reality" {
			if p["pbk"] == "" {
				return nil, fmt.Errorf("в ссылке нет pbk (публичный ключ reality)")
			}
			r := map[string]any{"enabled": true, "public_key": p["pbk"]}
			if p["sid"] != "" {
				r["short_id"] = p["sid"]
			}
			tls["reality"] = r
		}
		out["tls"] = tls
	case "none":
	default:
		return nil, fmt.Errorf("security %q не поддержан", security)
	}
	return out, nil
}

// wsTransport — WebSocket. ?ed=N в пути — соглашение Xray о ранних данных:
// серверу уходит путь без него, данные — в Sec-WebSocket-Protocol. alpn из
// ссылки не берём: с h2 рукопожатие WebSocket не пройдёт.
func wsTransport(path, host string) map[string]any {
	if path == "" {
		path = "/"
	}
	t := map[string]any{"type": "ws"}
	if base, query, ok := strings.Cut(path, "?"); ok {
		if q, err := url.ParseQuery(query); err == nil {
			if ed, err := strconv.Atoi(q.Get("ed")); err == nil && ed > 0 {
				t["max_early_data"] = ed
				t["early_data_header_name"] = "Sec-WebSocket-Protocol"
				q.Del("ed")
				path = base
				if rest := q.Encode(); rest != "" {
					path += "?" + rest
				}
			}
		}
	}
	t["path"] = path
	if host != "" {
		t["headers"] = map[string]any{"Host": host}
	}
	return t
}

func unesc(s string) string {
	if v, err := url.QueryUnescape(s); err == nil {
		return v
	}
	return s
}
