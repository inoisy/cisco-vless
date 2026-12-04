package singbox

import (
	"reflect"
	"testing"
)

func TestVLESSWebSocket(t *testing.T) {
	out, err := vlessOutbound("vless://u@ex.com:443?type=ws&security=tls&sni=ex.com&alpn=h2&host=h.com&path=%2Fa%3Fed%3D2048%26x%3D1", "t")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"type": "ws", "path": "/a?x=1",
		"max_early_data": 2048, "early_data_header_name": "Sec-WebSocket-Protocol",
		"headers": map[string]any{"Host": "h.com"},
	}
	if !reflect.DeepEqual(out["transport"], want) {
		t.Fatalf("transport = %v", out["transport"])
	}
	if _, ok := out["tls"].(map[string]any)["alpn"]; ok {
		t.Fatal("alpn не должен попадать в конфиг ws")
	}

	out, err = vlessOutbound("vless://u@ex.com:443?type=ws&security=tls", "t")
	if err != nil || !reflect.DeepEqual(out["transport"], map[string]any{"type": "ws", "path": "/"}) {
		t.Fatalf("без path и host: %v, %v", out["transport"], err)
	}
	if _, err := vlessOutbound("vless://u@ex.com:443?type=xhttp", "t"); err == nil {
		t.Fatal("xhttp должен отклоняться")
	}
}
