package httpapi

import (
	"bytes"
	"encoding/json"
	"github.com/google/uuid"
	"os"
	"os/exec"
	"testing"
)

func TestQRArtwork(t *testing.T) {
	if testing.Short() || os.Getenv("QR_LOCAL_TEST") != "1" {
		t.Skip()
	}
	t.Setenv("PINGCHAT_QR_BRAND_QA", "1")
	var input bytes.Buffer
	for i := 0; i < 24; i++ {
		scan, _ := qrSecret()
		payload := "pingchat://web-login/" + uuid.NewString() + "/" + scan
		image, err := renderLoginQR(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.NewEncoder(&input).Encode(map[string]any{"payload": payload, "image": image}); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("node", "../../tests/qr/decode.mjs")
	cmd.Stdin = &input
	out, err := cmd.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatal(err)
	}
}
