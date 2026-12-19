package bucket

import "testing"

func TestBaselineValidate(t *testing.T) {
	b := Baseline("https://app.example")
	if b.NoncurrentDays != 30 || b.IncomingDays != 1 {
		t.Fatalf("Baseline = %+v", b)
	}
	if err := b.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
	for _, o := range []string{"", "https://app.example/path", "https://app.example?q=1", "https://u@app.example", "ftp://app.example"} {
		if Baseline(o).Validate() == nil {
			t.Errorf("origin %q accepted", o)
		}
	}
	bad := b
	bad.NoncurrentDays = 0
	if bad.Validate() == nil {
		t.Error("NoncurrentDays 0 accepted")
	}
	bad = b
	bad.LogBucket = "Bad_Bucket"
	if bad.Validate() == nil {
		t.Error("bad LogBucket accepted")
	}
	good := b
	good.LogBucket = "acme-logs"
	if err := good.Validate(); err != nil {
		t.Errorf("good LogBucket: %v", err)
	}
}

func TestPublicPrefixes(t *testing.T) {
	ok := Baseline("https://app.example")
	ok.PublicPrefixes = []string{"photos/", "files/", "a/b/"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if !ok.Public() || !ok.IsPublicKey("photos/x/web") || ok.IsPublicKey("incoming/x") || ok.IsPublicKey("photo/x") {
		t.Fatal("IsPublicKey")
	}
	if Baseline("https://app.example").Public() {
		t.Fatal("baseline is public")
	}
	for _, bad := range []string{"", "/", "photos", "/photos/", "incoming/", "incoming/x/", "./", "../", "a//", "a/./", ".hidden/", "a*/", "a/../b/"} {
		tpl := Baseline("https://app.example")
		tpl.PublicPrefixes = []string{bad}
		if err := tpl.Validate(); err == nil {
			t.Errorf("%q: Validate accepted it", bad)
		}
	}
}
