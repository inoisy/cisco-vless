package daemon

import (
	"testing"

	"github.com/inoisy/cisco-vless/internal/singbox"
)

// run прогоняет проверки с потерями lost (из 4) и возвращает группу после каждой.
func run(j *judge, now string, lost ...int) string {
	for _, l := range lost {
		now = j.next(now, l, 4)
	}
	return now
}

func TestJudge(t *testing.T) {
	const own, res = singbox.GroupMain, singbox.GroupReserve
	for _, c := range []struct {
		name string
		now  string
		lost []int
		want string
	}{
		{"стабильно", own, []int{0, 0, 0, 0}, own},
		{"разовая потеря", own, []int{0, 1, 0, 0, 0, 1, 0}, own},
		{"половина разом", own, []int{0, 2}, res},
		{"лёг совсем — сразу", own, []int{4}, res},
		{"мигает: каждое четвёртое соединение", own, []int{1, 0, 1, 0, 1}, res},
		{"ожил, но рано", res, []int{0, 0, 0, 0, 0, 0, 0}, res},
		{"потеря сбрасывает счёт", res, []int{0, 0, 0, 0, 0, 0, 0, 1, 0}, res},
		{"стабилен — обратно", res, []int{0, 0, 0, 0, 0, 0, 0, 0}, own},
	} {
		if got := run(&judge{}, c.now, c.lost...); got != c.want {
			t.Errorf("%s: %s, ждали %s", c.name, got, c.want)
		}
	}

	// После возврата прежние потери не считаются.
	j := &judge{}
	now := run(j, own, 4)
	now = run(j, now, 0, 0, 0, 0, 0, 0, 0, 0)
	if now = run(j, now, 1); now != own {
		t.Errorf("после возврата: %s", now)
	}
}

func TestListServers(t *testing.T) {
	conf := []byte(`{"outbounds":[
		{"type":"selector","tag":"proxy","outbounds":["main","reserve"]},
		{"type":"urltest","tag":"main","outbounds":["DE"]},
		{"type":"vless","tag":"DE","server":"192.0.2.10","uuid":"secret"},
		{"type":"urltest","tag":"reserve","outbounds":["NL"]},
		{"type":"hysteria2","tag":"NL","server":"nl.example.com","password":"secret"},
		{"type":"direct","tag":"direct"}]}`)
	p := clashProxy{History: []struct {
		Delay int `json:"delay"`
	}{{Delay: 42}}}
	got, err := listServers(conf, map[string]clashProxy{"proxy": {Now: "reserve"}, "reserve": {Now: "NL"}, "main": {Now: "DE"}, "NL": p})
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	if got[0] != (Server{Name: "DE", Host: "192.0.2.10", Type: "vless"}) {
		t.Errorf("%+v", got[0])
	}
	if got[1] != (Server{Name: "NL", Host: "nl.example.com", Type: "hysteria2", Reserve: true, Active: true, Delay: 42}) {
		t.Errorf("%+v", got[1])
	}
	// vless выключен — без отметок.
	if got, _ = listServers(conf, nil); got[1].Active || got[1].Delay != 0 {
		t.Errorf("%+v", got[1])
	}
}
