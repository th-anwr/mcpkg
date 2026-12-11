package auditreceiver

import (
	"bytes"
	"database/sql"
	"net/http/httptest"
	"testing"
	"time"
)

func TestUnauthenticatedPayloadNeverTouchesDatabase(t *testing.T) {
	h := Receiver{DB: &sql.DB{}, Key: bytes.Repeat([]byte{7}, 32), Now: time.Now}
	r := httptest.NewRequest("POST", "https://archive.invalid/events", bytes.NewBufferString(`{"event_id":"evt_x"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("got %d", w.Code)
	}
}
