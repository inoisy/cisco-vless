package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/inoisy/cisco-vless/internal/singbox"
)

// Резерв vless: свои серверы — группа main, резервные (после | в настройке) —
// reserve, proxy — selector между ними. Переключает служба через clash API.
//
// Проверке urltest верить нельзя: она раз в минуту делает один запрос, и
// сервер, у которого виснет каждое четвёртое соединение, для неё живой и
// быстрый. Поэтому служба сама открывает через main несколько новых
// соединений подряд (probe-вход sing-box) и считает потери.
const (
	clashAddr  = "127.0.0.1:19097"
	probeAddr  = "127.0.0.1:19098"
	probeURL   = "https://www.gstatic.com/generate_204"
	probeWait  = 4 * time.Second
	probeEvery = 15 * time.Second
	probeFirst = 5 * time.Second // первые probeFast проверок: плохой старт виден сразу
	probeFast  = 4
	probeCount = 4
)

// clashSecret — секрет clash API и probe-входа. Один на установку, в файле
// root 600: если служба поднимет прежний singbox.json, секрет в нём тот же.
func (m *Manager) clashSecret() (string, error) {
	f := filepath.Join(m.paths.Etc, "clash-secret")
	if b, err := os.ReadFile(f); err == nil && len(strings.TrimSpace(string(b))) >= 16 {
		return strings.TrimSpace(string(b)), nil
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	s := hex.EncodeToString(b)
	if err := os.WriteFile(f, []byte(s+"\n"), 0o600); err != nil {
		return "", err
	}
	return s, nil
}

// --- решение ---------------------------------------------------------------

// Пороги: уходим быстро, возвращаемся осторожно — каждое переключение рвёт
// открытые соединения.
const (
	judgeWindow = 5 // проверок в окне
	judgeLost   = 3 // столько потерь в окне — на резерв
	judgeClean  = 8 // столько проверок подряд без потерь — обратно (~2 мин)
)

// judge решает, на какой группе быть, по потерям на своих серверах.
type judge struct {
	lost  []int // потери в последних проверках
	clean int   // проверок подряд без потерь
}

// next — группа после очередной проверки: lost из total соединений потеряно.
func (j *judge) next(now string, lost, total int) string {
	if lost == 0 {
		j.clean++
	} else {
		j.clean = 0
	}
	j.lost = append(j.lost, lost)
	if len(j.lost) > judgeWindow {
		j.lost = j.lost[1:]
	}
	if now == singbox.GroupReserve {
		if j.clean >= judgeClean {
			j.lost = nil
			return singbox.GroupMain
		}
		return now
	}
	sum := 0
	for _, l := range j.lost {
		sum += l
	}
	if 2*lost >= total || sum >= judgeLost { // половина разом — ждать нечего
		j.clean = 0
		return singbox.GroupReserve
	}
	return now
}

// --- sing-box --------------------------------------------------------------

type clash struct {
	addr, secret string
	c            *http.Client
}

func newClash(secret string) clash {
	// Proxy: nil — переменные окружения службы не должны увести запрос.
	return clash{clashAddr, secret, &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}}
}

func (c clash) do(method, path string, in, out any) error {
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return err
		}
	}
	req, err := http.NewRequest(method, "http://"+c.addr+path, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	resp, err := c.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type clashProxy struct {
	Now     string `json:"now"`
	History []struct {
		Delay int `json:"delay"`
	} `json:"history"`
}

func (c clash) proxies() (map[string]clashProxy, error) {
	var r struct {
		Proxies map[string]clashProxy `json:"proxies"`
	}
	return r.Proxies, c.do("GET", "/proxies", nil, &r)
}

func (c clash) choose(group string) error {
	return c.do("PUT", "/proxies/proxy", map[string]string{"name": group}, nil)
}

// measure замеряет задержку серверов группы. Сам sing-box с группой, через
// которую нет трафика, не спешит: резерв минуту числился бы мёртвым.
func (c clash) measure(group string) {
	c.c = &http.Client{Timeout: 10 * time.Second, Transport: c.c.Transport}
	q := url.Values{"timeout": {"5000"}, "url": {probeURL}}
	if err := c.do("GET", "/group/"+group+"/delay?"+q.Encode(), nil, nil); err != nil {
		log.Printf("vless: замер %s: %v", group, err)
	}
}

// probe открывает через группу n новых соединений сразу и возвращает, сколько
// не ответило. Вход probe требует имя группы и секрет.
func probe(addr, group, secret, target string, n int) int {
	proxy := &url.URL{Scheme: "http", Host: addr, User: url.UserPassword(group, secret)}
	lost := make(chan bool, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
			defer tr.CloseIdleConnections()
			ctx, cancel := context.WithTimeout(context.Background(), probeWait)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
			if err != nil {
				lost <- true
				return
			}
			resp, err := tr.RoundTrip(req)
			if err == nil {
				resp.Body.Close()
			}
			lost <- err != nil || resp.StatusCode >= 500
		}()
	}
	wg.Wait()
	close(lost)
	sum := 0
	for l := range lost {
		if l {
			sum++
		}
	}
	return sum
}

// watchReserve живёт, пока жив sing-box p.
func (m *Manager) watchReserve(p *proc, secret string) {
	defer m.setOnReserve(false)
	c := newClash(secret)
	var j judge
	dead := 0 // проверок подряд, когда резерв молчит, а свои отвечают
	measured := false
	wait := time.Second
	for n := 0; ; n++ {
		if n > 0 {
			wait = probeEvery
			if n < probeFast {
				wait = probeFirst
			}
		}
		select {
		case <-p.done:
			return
		case <-time.After(wait):
		}
		ps, err := c.proxies()
		if err != nil {
			continue // sing-box ещё поднимается или уже гаснет
		}
		if _, ok := ps[singbox.GroupReserve]; !ok {
			return // одна из частей настройки не дала серверов — групп нет
		}
		if !measured {
			measured = true
			go c.measure(singbox.GroupReserve)
		}
		now := ps["proxy"].Now
		m.setOnReserve(now == singbox.GroupReserve)
		lost := probe(probeAddr, singbox.GroupMain, secret, probeURL, probeCount)
		to := j.next(now, lost, probeCount)
		if now == singbox.GroupReserve && to == now && 2*lost < probeCount {
			if probe(probeAddr, now, secret, probeURL, probeCount) == probeCount {
				dead++
			} else {
				dead = 0
			}
			if dead >= 2 { // мигающие свои лучше мёртвого резерва
				to, j = singbox.GroupMain, judge{}
			}
		}
		if to == now {
			continue
		}
		// Интернет пропал весь или резерв сам болеет — прыгать незачем.
		if to == singbox.GroupReserve && 2*probe(probeAddr, to, secret, probeURL, probeCount) >= probeCount {
			continue
		}
		if err := c.choose(to); err != nil {
			log.Printf("vless: переключение на %s: %v", to, err)
			continue
		}
		m.setOnReserve(to == singbox.GroupReserve)
		m.mu.Lock()
		m.lastReserve = to == singbox.GroupReserve
		m.mu.Unlock()
		if to == singbox.GroupReserve {
			log.Printf("vless: свои серверы теряют соединения (в последней проверке %d из %d) — перешёл на резерв", lost, probeCount)
		} else {
			if dead >= 2 {
				log.Printf("vless: резерв не отвечает — вернулся на свои серверы")
			} else {
				log.Printf("vless: свои серверы снова стабильны — вернулся с резерва")
			}
			dead = 0
		}
	}
}

func (m *Manager) setOnReserve(v bool) {
	m.mu.Lock()
	m.onReserve = v
	m.mu.Unlock()
}

// --- список серверов ---------------------------------------------------------

// Server — сервер vless для окна и CLI. Без ключей и паролей.
type Server struct {
	Name    string `json:"name"`
	Host    string `json:"host"`
	Type    string `json:"type"`
	Reserve bool   `json:"reserve"`
	Active  bool   `json:"active"`          // трафик идёт через него
	Delay   int    `json:"delay,omitempty"` // мс, последняя проверка; 0 — не ответил
}

type Servers struct {
	Running bool     `json:"running"`
	Servers []Server `json:"servers"`
}

// Servers — серверы из действующего singbox.json; при включённом vless — с
// задержкой и отметкой текущего.
func (m *Manager) Servers() (Servers, error) {
	res := Servers{Servers: []Server{}}
	b, err := os.ReadFile(m.paths.SingBoxFile())
	if os.IsNotExist(err) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	_, vless := m.procs()
	res.Running = vless.alive()
	var live map[string]clashProxy
	if res.Running {
		if secret, err := m.clashSecret(); err == nil {
			live, _ = newClash(secret).proxies()
		}
	}
	res.Servers, err = listServers(b, live)
	return res, err
}

func listServers(conf []byte, live map[string]clashProxy) ([]Server, error) {
	var c struct {
		Outbounds []struct {
			Type, Tag, Server string
			Outbounds         []string
		}
	}
	if err := json.Unmarshal(conf, &c); err != nil {
		return nil, err
	}
	reserve := map[string]bool{}
	for _, o := range c.Outbounds {
		if o.Tag == singbox.GroupReserve {
			for _, t := range o.Outbounds {
				reserve[t] = true
			}
		}
	}
	active := "proxy"
	for i := 0; i < 3 && live[active].Now != ""; i++ { // selector → urltest → сервер
		active = live[active].Now
	}
	list := []Server{}
	for _, o := range c.Outbounds {
		if o.Server == "" {
			continue
		}
		s := Server{Name: o.Tag, Host: o.Server, Type: o.Type, Reserve: reserve[o.Tag], Active: live != nil && o.Tag == active}
		if h := live[o.Tag].History; len(h) > 0 {
			s.Delay = h[len(h)-1].Delay
		}
		list = append(list, s)
	}
	return list, nil
}
