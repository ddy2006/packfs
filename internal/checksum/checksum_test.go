package checksum

import (
	"encoding/hex"
	"testing"
)

func TestOfficialVectors(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{
			name: "empty",
			in:   "",
			want: "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262",
		},
		{
			name: "abc",
			in:   "abc",
			want: "6437b3ac38465133ffb63b75273a8db548c558465d79db03fd359c6cd5bd9d85",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Hex([]byte(tc.in)); got != tc.want {
				t.Fatalf("Hex(%q)=%s, want %s", tc.in, got, tc.want)
			}
			sum := Sum256([]byte(tc.in))
			if got := hex.EncodeToString(sum[:]); got != tc.want {
				t.Fatalf("Sum256(%q)=%s, want %s", tc.in, got, tc.want)
			}
			h := New()
			if _, err := h.Write([]byte(tc.in)); err != nil {
				t.Fatal(err)
			}
			if got := hex.EncodeToString(h.Sum(nil)); got != tc.want {
				t.Fatalf("New().Sum(%q)=%s, want %s", tc.in, got, tc.want)
			}
		})
	}
}
