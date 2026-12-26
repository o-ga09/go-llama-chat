package cloudrun_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"

	"github.com/o-ga09/go-llama-chat/internal/cloudrun"
)

const jobName = "projects/p/locations/asia-northeast1/jobs/worker"

func TestLaunch(t *testing.T) {
	tests := []struct {
		name, body string
		status     int
		wantErr    string
	}{
		{"正常系: 起動を指示し、終わるのは待たない", `{"name":"operations/1"}`, 200, ""},
		{"異常系: 権限がない", `{"error":{"code":403,"message":"permission denied"}}`, 403, "permission denied"},
		{"異常系: 起動できなかった", `{"name":"operations/1","done":true,"error":{"code":8,"message":"no quota"}}`, 200, "no quota"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requested string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requested = r.Method + " " + r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer api.Close()
			job, err := cloudrun.OpenJob(t.Context(), jobName, option.WithEndpoint(api.URL), option.WithoutAuthentication())
			require.NoError(t, err)

			err = job.Launch(t.Context())

			assert.Equal(t, "POST /v2/"+jobName+":run", requested)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestOpenJob_InvalidName(t *testing.T) {
	for _, name := range []string{"worker", "projects/p/locations/r/jobs/", "projects/p/locations/r/jobs/a/../b"} {
		_, err := cloudrun.OpenJob(t.Context(), name, option.WithoutAuthentication())
		assert.Error(t, err, name)
	}
}
