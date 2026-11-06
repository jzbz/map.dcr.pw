package server

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"testing/fstest"
)

func TestAssetVersion(t *testing.T) {
	data := []byte("body{color:red}")
	fsys := fstest.MapFS{
		"css/app.css": &fstest.MapFile{Data: data},
	}

	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])[:10]

	got := assetVersion(fsys, "css/app.css")
	if got != want {
		t.Errorf("assetVersion(present) = %q, want %q", got, want)
	}
	// Checked against the result, not want: want is sliced to 10 above, so
	// its length would pass whatever assetVersion returned.
	if len(got) != 10 {
		t.Errorf("hash length = %d, want 10", len(got))
	}

	// Missing file and a nil FS both fall back to defaultAssetVersion.
	if got := assetVersion(fsys, "css/missing.css"); got != defaultAssetVersion {
		t.Errorf("assetVersion(missing) = %q, want \"dev\"", got)
	}
	if got := assetVersion(nil, "anything"); got != defaultAssetVersion {
		t.Errorf("assetVersion(nil fs) = %q, want \"dev\"", got)
	}
}
