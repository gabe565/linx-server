package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gabe565.com/linx-server/internal/backends"
	"github.com/stretchr/testify/assert"
)

func TestFileDisplayChecksum(t *testing.T) {
	const checksum = "0123456789abcdef"
	for name, burn := range map[string]bool{"normal": false, "burn after read": true} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/file.txt", nil)
			r.Header.Set("Accept", "application/json")
			FileDisplay(w, r, "file.txt", backends.Metadata{
				Checksum: checksum, ModTime: time.Now(), BurnAfterRead: burn,
			})
			assert.Equal(t, http.StatusOK, w.Code)
			if burn {
				assert.Empty(t, w.Header().Get("ETag"))
				assert.NotContains(t, w.Body.String(), checksum)
			} else {
				assert.Contains(t, w.Header().Get("ETag"), checksum)
			}
		})
	}
}
