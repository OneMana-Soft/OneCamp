package helpers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// BH1-C1 (24 Nov 2026): WriteJSON indented every answer with tabs. On a large
// answer that cost 3-4x the time and 4-5x the bytes of a plain encoding (the
// 3,000-row table bundle: 63.8 ms and 24 MB against 19.9 ms and 5.4 MB). Nothing
// reads the whitespace; the answer is the same JSON without it.
func TestWriteJSONAnswersWithoutIndentation(t *testing.T) {
	data := Envolope{"msg": "ok", "data": Envolope{"rows": []string{"a", "b"}, "count": 2, "table": map[string]string{"name": "Launch budget"}}}
	rec := httptest.NewRecorder()
	WriteJSON(rec, http.StatusOK, data)

	want, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.Body.Bytes(); !bytes.Equal(got, want) {
		t.Fatalf("the answer isn't the plain encoding:\n got %q\nwant %q", got, want)
	}
	if bytes.ContainsAny(rec.Body.Bytes(), "\n\t") {
		t.Fatalf("the answer carries indentation: %q", rec.Body.Bytes())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" || rec.Code != http.StatusOK {
		t.Fatalf("headers moved: %d %q", rec.Code, ct)
	}
}
