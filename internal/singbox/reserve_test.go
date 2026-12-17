package singbox

import (
	"strings"
	"testing"
)

func link(host, port, name string) string {
	r := strings.Replace(reality, "ex.com:443", host+":"+port, 1)
	return strings.Replace(r, "#name", "#"+name, 1)
}

func outByTag(t *testing.T, m map[string]any, tag string) map[string]any {
	t.Helper()
	for _, o := range m["outbounds"].([]any) {
		if om := o.(map[string]any); om["tag"] == tag {
			return om
		}
	}
	t.Fatalf("нет outbound %s", tag)
	return nil
}

// Свои серверы — main, после | — reserve, proxy — selector с main по умолчанию.
func TestReserveGroups(t *testing.T) {
	own := link("192.0.2.10", "443", "DE") + " " + link("192.0.2.10", "8443", "DE-8443")
	res := link("198.51.100.7", "443", "NYB")
	b, err := Config(own+"\n|\n"+res, Options{GOOS: "darwin", ClashAPI: "127.0.0.1:19097", ClashSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	m := parse(t, b)
	sel := outByTag(t, m, "proxy")
	if sel["type"] != "selector" || sel["default"] != GroupMain {
		t.Fatalf("proxy: %v", sel)
	}
	if g := outByTag(t, m, GroupMain); g["type"] != "urltest" || len(g["outbounds"].([]any)) != 2 {
		t.Fatalf("main: %v", g)
	}
	// Один резервный сервер — всё равно группа: служба спрашивает /group/reserve.
	if g := outByTag(t, m, GroupReserve); g["type"] != "urltest" || g["outbounds"].([]any)[0] != "NYB" {
		t.Fatalf("reserve: %v", g)
	}
	api := m["experimental"].(map[string]any)["clash_api"].(map[string]any)
	if api["external_controller"] != "127.0.0.1:19097" || api["secret"] != "s" {
		t.Fatalf("clash_api: %v", api)
	}

	// Без резерва — как раньше: urltest proxy, без clash API.
	b, _ = Config(own, Options{GOOS: "darwin"})
	m = parse(t, b)
	if outByTag(t, m, "proxy")["type"] != "urltest" || m["experimental"] != nil {
		t.Fatalf("без резерва: %s", b)
	}
	// Резерв не разобрался — работаем на своих.
	b, err = Config(own+" | vless://bad", Options{GOOS: "darwin"})
	if err != nil || outByTag(t, parse(t, b), "proxy")["type"] != "urltest" {
		t.Fatalf("плохой резерв: %v %s", err, b)
	}
}

func TestSplitReserve(t *testing.T) {
	m, r := SplitReserve("a b | c")
	if m != "a\nb" || r != "c" {
		t.Fatalf("%q %q", m, r)
	}
	if m, r := SplitReserve("a b"); m != "a\nb" || r != "" {
		t.Fatalf("%q %q", m, r)
	}
	if subs, links := Sources("https://x/1 | https://y/2 " + reality); len(subs) != 2 || len(links) != 1 {
		t.Fatalf("Sources: %v %v", subs, links)
	}
	if err := CheckSources(reality + " | https://y/2"); err != nil {
		t.Fatal(err)
	}
	if err := CheckSources(reality + " | https://y/2 | " + reality); err == nil {
		t.Fatal("два разделителя — ждали ошибку")
	}
}

// Резолвятся обе части; своих не осталось — резерв становится основным.
func TestResolveReserve(t *testing.T) {
	a, b := link("192.0.2.10", "443", "DE"), link("198.51.100.7", "443", "NYB")
	got, _, err := Resolve(a+" | "+b, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if m, r := SplitReserve(got); m != a || r != b {
		t.Fatalf("got %q", got)
	}
	got, _, err = Resolve("https://127.0.0.1:1/x | "+b, func(string) string { return t.TempDir() + "/none" })
	if err != nil || strings.Contains(got, ReserveSep) || strings.TrimSpace(got) != b {
		t.Fatalf("без своих: %q %v", got, err)
	}
}

// Хосты подписок — без IP, порта и повторов, из обеих частей настройки.
func TestSubHostnames(t *testing.T) {
	got := SubHostnames("https://sub.example.com:9443/tok " + reality + " | https://203.0.113.5/x https://sub.example.com/y https://res.example.org/z")
	if strings.Join(got, ",") != "sub.example.com,res.example.org" {
		t.Fatalf("%v", got)
	}
}

// Вход проверок: по имени пользователя — в свою группу, правила раньше прочих.
func TestProbeInbound(t *testing.T) {
	a, b := link("192.0.2.10", "443", "DE"), link("198.51.100.7", "443", "NL")
	o := Options{GOOS: "darwin", ClashAPI: "127.0.0.1:1", ClashSecret: "s", ProbeAddr: "127.0.0.1:2"}
	conf, err := Config(a+" | "+b, o)
	if err != nil {
		t.Fatal(err)
	}
	m := parse(t, conf)
	if in := m["inbounds"].([]any); len(in) != 2 || in[1].(map[string]any)["listen_port"].(float64) != 2 {
		t.Fatalf("inbounds: %v", in)
	}
	for i, g := range []string{GroupMain, GroupReserve} {
		r := m["route"].(map[string]any)["rules"].([]any)[i].(map[string]any)
		if r["outbound"] != g || r["auth_user"].([]any)[0] != g {
			t.Fatalf("правило %d: %v", i, r)
		}
	}
	// Без резерва групп нет — нет и входа.
	conf, _ = Config(a+" "+b, o)
	if in := parse(t, conf)["inbounds"].([]any); len(in) != 1 {
		t.Fatalf("inbounds: %v", in)
	}
}

func TestStartOnReserve(t *testing.T) {
	a, b := link("192.0.2.10", "443", "DE"), link("198.51.100.7", "443", "NL")
	for spec, want := range map[string]any{a + " | " + b: GroupReserve, a + " " + b: nil} {
		conf, err := Config(spec, Options{GOOS: "darwin", OnReserve: true})
		if err != nil {
			t.Fatal(err)
		}
		if got := parse(t, conf)["outbounds"].([]any)[0].(map[string]any)["default"]; got != want {
			t.Errorf("default: %v, ждали %v", got, want)
		}
	}
}
