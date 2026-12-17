package singbox

import (
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// URLTest — проверка живости серверов группы: полный запрос через сервер, как
// пинг в Happ. tolerance — пока текущий сервер не медленнее лучшего на столько,
// не переключаемся: соединения не рвутся из-за дрожания задержки.
const (
	urlTestURL       = "https://www.gstatic.com/generate_204"
	urlTestInterval  = "1m"
	urlTestTolerance = 150
	// Большая подписка: проверять сотню серверов раз в минуту — гигабайт в сутки.
	urlTestMany         = 20
	urlTestManyInterval = "5m"
)

// Outbounds — outbound'ы из ссылок. Одна ссылка — outbound proxy, ошибка
// ссылки — ошибка. Несколько — каждая под своим именем (из #имени), плюс
// группа urltest с тегом proxy; ссылки, которые не разобрались, пропускаются,
// ошибка — только если не осталось ни одной.
//
// Ссылки после разделителя | — резерв (см. SplitReserve): свои и резервные
// серверы — группы urltest main и reserve, proxy — selector между ними, по
// умолчанию main. Переключает служба (Watch): urltest выбирает по задержке и
// без приоритета ушёл бы на резерв, как только тот окажется быстрее.
func Outbounds(links string) ([]any, error) {
	mainLinks, reserveLinks := SplitReserve(links)
	if reserveLinks == "" {
		return group(strings.Fields(mainLinks), "proxy", map[string]bool{})
	}
	seen := map[string]bool{GroupMain: true, GroupReserve: true}
	mainOuts, err := group(strings.Fields(mainLinks), GroupMain, seen)
	if err != nil {
		return nil, err
	}
	reserveOuts, rerr := group(strings.Fields(reserveLinks), GroupReserve, seen)
	if rerr != nil { // резерв не разобрался — работаем без него
		return group(strings.Fields(mainLinks), "proxy", map[string]bool{})
	}
	sel := map[string]any{
		"type":                        "selector",
		"tag":                         "proxy",
		"outbounds":                   []string{GroupMain, GroupReserve},
		"default":                     GroupMain,
		"interrupt_exist_connections": true,
	}
	return append(append([]any{sel}, mainOuts...), reserveOuts...), nil
}

// Группы при резерве.
const (
	GroupMain    = "main"
	GroupReserve = "reserve"
)

// group — outbound'ы ссылок и группа urltest с тегом tag. Одна ссылка без
// резерва (tag proxy) — сам outbound под этим тегом. seen — занятые теги.
func group(list []string, tag string, seen map[string]bool) ([]any, error) {
	if len(list) == 0 {
		return nil, fmt.Errorf("нет ссылки vless://")
	}
	if len(list) == 1 && tag == "proxy" {
		out, err := outbound(list[0], "proxy")
		if err != nil {
			return nil, err
		}
		return []any{out}, nil
	}
	seen["proxy"], seen["direct"] = true, true

	var outs []any
	var tags []string
	var skipped []string
	for i, l := range list {
		name := linkName(l)
		if name == "" {
			name = tag + "-" + strconv.Itoa(i+1)
		}
		for base, n := name, 2; seen[name]; n++ {
			name = base + "-" + strconv.Itoa(n)
		}
		out, err := outbound(l, name)
		if err != nil {
			skipped = append(skipped, name+": "+err.Error())
			continue
		}
		seen[name] = true
		outs = append(outs, out)
		tags = append(tags, name)
	}
	if len(outs) == 0 {
		return nil, fmt.Errorf("ни одна ссылка не подошла: %s", strings.Join(skipped, "; "))
	}
	interval := urlTestInterval
	if len(tags) > urlTestMany {
		interval = urlTestManyInterval
	}
	g := map[string]any{
		"type":      "urltest",
		"tag":       tag,
		"outbounds": tags,
		"url":       urlTestURL,
		"interval":  interval,
		"tolerance": urlTestTolerance,
	}
	return append([]any{g}, outs...), nil
}

func outbound(link, tag string) (map[string]any, error) {
	switch {
	case strings.HasPrefix(link, "vless://"):
		return vlessOutbound(link, tag)
	case strings.HasPrefix(link, "hysteria2://"), strings.HasPrefix(link, "hy2://"):
		return hy2Outbound(link, tag)
	}
	return nil, fmt.Errorf("не похоже на ссылку vless://uuid@host:port?...")
}

func linkName(link string) string {
	_, frag, ok := strings.Cut(link, "#")
	if !ok {
		return ""
	}
	return strings.TrimSpace(unesc(frag))
}

// hy2Outbound — outbound из ссылки hysteria2://пароль@host:port?sni=&insecure=1&obfs=salamander&obfs-password=.
func hy2Outbound(link, tag string) (map[string]any, error) {
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("плохая ссылка hysteria2")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("плохой порт %q", u.Port())
	}
	pass := u.User.Username()
	if p, ok := u.User.Password(); ok {
		pass += ":" + p
	}
	if pass == "" {
		return nil, fmt.Errorf("в ссылке hysteria2 нет пароля")
	}
	q := u.Query()
	tls := map[string]any{"enabled": true}
	if sni := q.Get("sni"); sni != "" {
		tls["server_name"] = sni
	}
	if q.Get("insecure") == "1" {
		tls["insecure"] = true
	}
	out := map[string]any{
		"type":        "hysteria2",
		"tag":         tag,
		"server":      u.Hostname(),
		"server_port": port,
		"password":    pass,
		"tls":         tls,
	}
	if o := q.Get("obfs"); o != "" {
		out["obfs"] = map[string]any{"type": o, "password": q.Get("obfs-password")}
	}
	return out, nil
}

// IsSubscription — в настройке vless ровно один адрес подписки.
func IsSubscription(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "https://") && !strings.ContainsAny(s, " \n\t")
}

// Sources делит настройку vless на подписки (https://) и ссылки. Через пробел
// в любом сочетании: подписка своего сервера плюс ссылки или подписки с
// другими выходами — упал один выход, urltest уходит на другой.
func Sources(spec string) (subs, links []string) {
	for _, f := range strings.Fields(spec) {
		if f == ReserveSep {
			continue
		}
		if strings.HasPrefix(f, "https://") {
			subs = append(subs, f)
		} else {
			links = append(links, f)
		}
	}
	return subs, links
}

// CheckSources — каждая запись настройки vless — ссылка vless://,
// hysteria2:// (hy2://) или адрес подписки https://.
func CheckSources(spec string) error {
	if strings.Count(" "+strings.Join(strings.Fields(spec), " ")+" ", " "+ReserveSep+" ") > 1 {
		return fmt.Errorf("разделитель резерва %s — не больше одного", ReserveSep)
	}
	for _, f := range strings.Fields(spec) {
		switch {
		case f == ReserveSep:
		case strings.HasPrefix(f, "vless://"), strings.HasPrefix(f, "hysteria2://"),
			strings.HasPrefix(f, "hy2://"), strings.HasPrefix(f, "https://"):
		default:
			scheme, _, _ := strings.Cut(f, "://")
			if len(scheme) > 12 {
				scheme = scheme[:12] + "…"
			}
			return fmt.Errorf("%q: нужна ссылка vless://, hysteria2:// или адрес подписки https://", scheme)
		}
	}
	return nil
}

// HasSubscription — в настройке есть хотя бы одна подписка.
func HasSubscription(spec string) bool {
	subs, _ := Sources(spec)
	return len(subs) > 0
}

// Resolve — ссылки для sing-box из настройки vless. Каждая подписка качается,
// копия — в cache(адрес); не скачалась — берётся копия, нет и копии —
// подписка пропускается. warns — что не скачалось; ошибка — только когда не
// осталось ни одной ссылки.
//
// Резерв (после |) резолвится отдельно и идёт в ответ после строки |; не
// осталось своих ссылок — резерв становится основными, без разделителя.
func Resolve(spec string, cache func(subURL string) string) (links string, warns []string, err error) {
	return resolve(spec, cache, Subscription)
}

// ResolveCached — как Resolve, но подписка с сохранённой копией не качается:
// до старта туннеля сервер подписки часто недоступен, и включение ждало бы
// таймаута. Свежую копию служба берёт потом, через туннель.
func ResolveCached(spec string, cache func(subURL string) string) (links string, warns []string, err error) {
	return resolve(spec, cache, func(u, file string) (string, error) {
		if b, err := os.ReadFile(file); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			return string(b), nil
		}
		return Subscription(u, file)
	})
}

type fetchFunc func(subURL, cache string) (string, error)

func resolve(spec string, cache func(string) string, fetch fetchFunc) (links string, warns []string, err error) {
	mainSpec, reserveSpec := SplitReserve(spec)
	subs, list := Sources(mainSpec)
	links, warns, err = resolveWith(subs, list, cache, fetch)
	if reserveSpec == "" {
		return links, warns, err
	}
	rsubs, rlist := Sources(reserveSpec)
	rlinks, rwarns, rerr := resolveWith(rsubs, rlist, cache, fetch)
	warns = append(warns, rwarns...)
	switch {
	case rerr != nil:
		return links, warns, err
	case err != nil:
		return rlinks, warns, nil
	}
	return links + ReserveSep + "\n" + rlinks, warns, nil
}

// ReserveSep — разделитель в настройке vless: до него свои источники, после —
// резервные (чужой сервис вроде vpnd). Резерв включается, только когда свои
// серверы не отвечают, и уступает им, как только они вернулись.
const ReserveSep = "|"

// SplitReserve делит настройку (или список ссылок) на свои и резервные.
func SplitReserve(spec string) (main, reserve string) {
	var m, r []string
	cur := &m
	for _, f := range strings.Fields(spec) {
		if f == ReserveSep {
			cur = &r
			continue
		}
		*cur = append(*cur, f)
	}
	return strings.Join(m, "\n"), strings.Join(r, "\n")
}

// HasReserve — в настройке есть резервные источники.
func HasReserve(spec string) bool {
	_, r := SplitReserve(spec)
	return r != ""
}

func resolveList(subs, list []string, cache func(string) string) (links string, warns []string, err error) {
	return resolveWith(subs, list, cache, Subscription)
}

func resolveWith(subs, list []string, cache func(string) string, fetch fetchFunc) (links string, warns []string, err error) {
	for _, u := range subs {
		got, serr := fetch(u, cache(u))
		if serr != nil {
			warns = append(warns, serr.Error())
		}
		list = append(list, strings.Fields(got)...)
	}
	if len(list) == 0 {
		return "", warns, fmt.Errorf("нет ни одной ссылки: %s", strings.Join(warns, "; "))
	}
	return strings.Join(list, "\n") + "\n", warns, nil
}

// FetchSubscriptions качает все подписки настройки vless — от пользователя
// (cvpn setup, значок): у него бывает путь до сервера подписки, которого нет
// у службы без туннеля. got — адрес → ссылки; warns — что не скачалось.
func FetchSubscriptions(spec string) (got map[string]string, warns []string) {
	subs, _ := Sources(spec)
	got = map[string]string{}
	for _, u := range subs {
		links, err := FetchSubscription(u)
		if err != nil {
			warns = append(warns, fmt.Sprintf("подписка %s не скачалась (%v) — служба попробует сама при vless on", SubHost(u), err))
			continue
		}
		got[u] = links
	}
	return got, warns
}

// SubHost — адрес подписки без пути: в пути токен, в логи и вывод — только хост.
func SubHost(subURL string) string {
	if u, err := url.Parse(subURL); err == nil && u.Host != "" {
		return u.Host
	}
	return "подписка"
}

// SubHostnames — имена хостов подписок настройки (без IP и порта). Им нужен
// VLESS: сервер подписки — обычно свой сервер, а его адрес бывает в
// geoip-ru (российский хостинг) и напрямую провайдер его режет.
func SubHostnames(spec string) []string {
	subs, _ := Sources(spec)
	var hosts []string
	seen := map[string]bool{}
	for _, s := range subs {
		u, err := url.Parse(s)
		if err != nil || u.Hostname() == "" || net.ParseIP(u.Hostname()) != nil || seen[u.Hostname()] {
			continue
		}
		seen[u.Hostname()] = true
		hosts = append(hosts, u.Hostname())
	}
	return hosts
}

// Subscription качает подписку (base64 или текст, ссылка на строку) и кладёт
// копию в cache. Не скачалась — отдаёт копию: подписка лежит на том же
// сервере, до которого может не быть пути, а качаем до старта туннеля.
func Subscription(subURL, cache string) (string, error) {
	links, err := fetchSubscription(subURL, 20*time.Second)
	if err == nil {
		_ = os.WriteFile(cache, []byte(links), 0o600) // копия — на случай, когда не скачается
		return links, nil
	}
	b, cerr := os.ReadFile(cache)
	if cerr != nil || len(b) == 0 {
		return "", fmt.Errorf("подписка %s: %w (и нет сохранённой копии)", SubHost(subURL), err)
	}
	return string(b), fmt.Errorf("подписка %s: %w — беру сохранённую копию", SubHost(subURL), err)
}

// FetchSubscription — ссылки из подписки без копии на диске.
func FetchSubscription(subURL string) (string, error) {
	return fetchSubscription(subURL, 20*time.Second)
}

func fetchSubscription(subURL string, timeout time.Duration) (string, error) {
	c := &http.Client{Timeout: timeout}
	resp, err := c.Get(subURL)
	if err != nil {
		if ue, ok := err.(*url.Error); ok { // в url.Error — адрес с токеном
			return "", ue.Err
		}
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(b))
	if !strings.Contains(text, "://") {
		dec, err := decodeB64(text)
		if err != nil {
			return "", fmt.Errorf("не base64 и не список ссылок")
		}
		text = dec
	}
	var links []string
	for _, l := range strings.Fields(text) {
		if strings.Contains(l, "://") {
			links = append(links, l)
		}
	}
	if len(links) == 0 {
		return "", fmt.Errorf("в подписке нет ссылок")
	}
	return strings.Join(links, "\n") + "\n", nil
}

func decodeB64(s string) (string, error) {
	s = strings.Join(strings.Fields(s), "")
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return string(b), nil
		}
	}
	return "", fmt.Errorf("не base64")
}
