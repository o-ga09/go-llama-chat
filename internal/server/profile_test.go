package server_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const icon = "data:image/png;base64,iVBORw0KGgo="

func TestProfile(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	call := func(method, path, body, want string) {
		t.Helper()
		status, _, got := do(t, method, f.url+"/api/profile"+path, body)
		require.Equal(t, 200, status, got)
		assert.JSONEq(t, want, got)
	}
	const google = `"google":{"clientId":"client-id","linked":false}`

	call("GET", "", "", `{"user":{"name":"","icon":""},"agent":{"icon":""},`+google+`}`)
	call("PUT", "/icons/user", `{"icon":"`+icon+`"}`, `{"user":{"name":"","icon":"`+icon+`"},"agent":{"icon":""},`+google+`}`)
	call("PUT", "/icons/agent", `{"icon":"`+icon+`"}`, `{"user":{"name":"","icon":"`+icon+`"},"agent":{"icon":"`+icon+`"},`+google+`}`)
	call("PUT", "/google", `{"name":"山田","picture":"https://example.com/a.png"}`,
		`{"user":{"name":"山田","icon":"https://example.com/a.png"},"agent":{"icon":"`+icon+`"},"google":{"clientId":"client-id","linked":true}}`)
	call("DELETE", "/google", "", `{"user":{"name":"","icon":"`+icon+`"},"agent":{"icon":"`+icon+`"},`+google+`}`)
	call("DELETE", "/icons/user", "", `{"user":{"name":"","icon":""},"agent":{"icon":"`+icon+`"},`+google+`}`)
	call("DELETE", "/icons/agent", "", `{"user":{"name":"","icon":""},"agent":{"icon":""},`+google+`}`)
}

func TestProfile_Errors(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	tests := []struct {
		name, method, path, body string
		want                     int
	}{
		{"異常系: 画像ではない", "PUT", "/icons/user", `{"icon":"https://example.com/a.png"}`, 400},
		{"異常系: 不正なJSON", "PUT", "/icons/user", `{`, 400},
		{"異常系: 未定義の対象", "PUT", "/icons/other", `{"icon":"` + icon + `"}`, 404},
		{"異常系: 未定義の対象のリセット", "DELETE", "/icons/other", "", 404},
		{"異常系: httpsではない画像のURL", "PUT", "/google", `{"name":"x","picture":"http://example.com/a.png"}`, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, _, body := do(t, tt.method, f.url+"/api/profile"+tt.path, tt.body)
			assert.Equal(t, tt.want, status)
			assert.Contains(t, body, `"error"`)
		})
	}
}
