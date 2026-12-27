package cloudsync

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A shop setup handler downloads its picture (the receipt logo, ut-docs#3387)
// like a catalogue image: over the store's own credential. A cloud that
// cannot be reached leaves the message waiting; it never fails it.
func TestShopSetupHandlerFetchesItsPicture(t *testing.T) {
	img := []byte("png-bytes")
	sum := hexSum(img)
	for _, down := range []bool{false, true} {
		cloud := &fakeCloud{directives: []map[string]any{
			{"id": "d1", "type": TypeSetReceiptLogo, "payload": map[string]any{"position": "left", "sha256": sum}},
		}}
		mux := http.NewServeMux()
		mux.Handle("/", cloud.handler())
		mux.HandleFunc("/v1/stores/catalog-images/"+sum, func(w http.ResponseWriter, r *http.Request) {
			if down {
				panic(http.ErrAbortHandler)
			}
			if r.Header.Get("Authorization") == "" {
				t.Error("no store credential")
			}
			_, _ = w.Write(img)
		})
		srv := httptest.NewServer(mux)
		var got []byte
		hooks := Hooks{ShopSetup: map[string]ShopSetupHook{TypeSetReceiptLogo: func(ctx context.Context, p ShopSetupPayload) (string, error) {
			b, err := FetchImage(ctx, p.ID("sha256"))
			got = b
			return "", err
		}}}
		err := Tick(context.Background(), testCfg(srv.URL), testDB(t), hooks)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if down {
			if len(cloud.results) != 0 {
				t.Fatalf("an unreachable cloud settled the message: %v", cloud.results)
			}
			continue
		}
		if !bytes.Equal(got, img) || len(cloud.results) != 1 || cloud.results[0]["status"] != "applied" {
			t.Fatalf("got %q, results %v", got, cloud.results)
		}
	}
	if _, err := FetchImage(context.Background(), sum); err == nil {
		t.Fatal("a handler outside a check-in has no way to download")
	}
}

// A refusal's key reaches the cloud, so my. words it in the owner's language.
func TestShopSetupRefusalKeepsItsKey(t *testing.T) {
	cloud := &fakeCloud{directives: []map[string]any{{"id": "d1", "type": TypeSetReceiptLogo, "payload": map[string]any{"position": "left"}}}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	hooks := Hooks{ShopSetup: map[string]ShopSetupHook{TypeSetReceiptLogo: func(context.Context, ShopSetupPayload) (string, error) {
		return "", &ReasonError{Key: "receipt_logo.error.changed", Message: "changed since"}
	}}}
	if err := Tick(context.Background(), testCfg(srv.URL), testDB(t), hooks); err != nil {
		t.Fatal(err)
	}
	if len(cloud.results) != 1 || cloud.results[0]["status"] != "failed" {
		t.Fatalf("results %v", cloud.results)
	}
	if data := cloud.resultData[0]; data["message_key"] != "receipt_logo.error.changed" {
		t.Fatalf("the key was lost: %v", cloud.results[0])
	}
}
