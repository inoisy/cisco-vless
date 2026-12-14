package daemon

import (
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
	"time"

	"github.com/inoisy/cisco-vless/internal/singbox"
)

// Резерв vless: свои серверы — группа main, резервные (после | в настройке) —
// reserve, proxy — selector между ними. urltest выбирает по задержке и
// приоритета не знает, поэтому переключает служба через clash API sing-box:
// main не ответила reserveFails проверок подряд — резерв; ответила — обратно.
const (
	clashAddr      = "127.0.0.1:19097"
	reserveEvery   = 30 * time.Second
	reserveFails   = 2
	reserveProbe   = "https://www.gstatic.com/generate_204"
	reserveTimeout = 8 * time.Second
)

// clashSecret — секрет clash API. Один на установку, в файле root 600: если
// служба поднимет прежний singbox.json (подписка не скачалась), секрет в нём
// тот же.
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

type clash struct {
	secret string
	c      *http.Client
}

func (c clash) do(method, path string, body any) (*http.Response, error) {
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req, err := http.NewRequest(method, "http://"+clashAddr+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.c.Do(req)
}

// alive — в группе есть сервер, который ответил.
func (c clash) alive(group string) bool {
	q := url.Values{"url": {reserveProbe}, "timeout": {fmt.Sprint(reserveTimeout.Milliseconds())}}
	resp, err := c.do("GET", "/group/"+group+"/delay?"+q.Encode(), nil)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var res map[string]int
	if json.NewDecoder(resp.Body).Decode(&res) != nil {
		return false
	}
	for _, d := range res {
		if d > 0 {
			return true
		}
	}
	return false
}

// selected — что сейчас выбрано в proxy.
func (c clash) selected() (string, error) {
	resp, err := c.do("GET", "/proxies/proxy", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var p struct {
		Now string `json:"now"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		return "", err
	}
	return p.Now, nil
}

func (c clash) choose(group string) error {
	resp, err := c.do("PUT", "/proxies/proxy", map[string]string{"name": group})
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// watchReserve живёт, пока жив sing-box p.
func (m *Manager) watchReserve(p *proc, secret string) {
	c := clash{secret: secret, c: &http.Client{Timeout: reserveTimeout + 4*time.Second}}
	fails := 0
	t := time.NewTicker(reserveEvery)
	defer t.Stop()
	for {
		select {
		case <-p.done:
			m.setOnReserve(false)
			return
		case <-t.C:
		}
		now, err := c.selected()
		if err != nil {
			continue // sing-box ещё поднимается или уже гаснет
		}
		if c.alive(singbox.GroupMain) {
			fails = 0
			if now == singbox.GroupReserve {
				if err := c.choose(singbox.GroupMain); err != nil {
					log.Printf("vless: вернуться с резерва: %v", err)
					continue
				}
				log.Printf("vless: свои серверы снова отвечают — ушёл с резерва")
			}
			m.setOnReserve(false)
			continue
		}
		fails++
		if fails < reserveFails || now == singbox.GroupReserve {
			m.setOnReserve(now == singbox.GroupReserve)
			continue
		}
		if !c.alive(singbox.GroupReserve) {
			log.Printf("vless: не отвечают ни свои серверы, ни резерв")
			continue
		}
		if err := c.choose(singbox.GroupReserve); err != nil {
			log.Printf("vless: переключить на резерв: %v", err)
			continue
		}
		log.Printf("vless: свои серверы не отвечают — работаю через резерв")
		m.setOnReserve(true)
	}
}

func (m *Manager) setOnReserve(v bool) {
	m.mu.Lock()
	m.onReserve = v
	m.mu.Unlock()
}
