package verity

import (
	"strings"
	"testing"
)

const hash = "1f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a7988"

func TestTable(t *testing.T) {
	p := Params{RootHash: hash, Salt: "ab12", DataBlocks: 1000}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	want := "1 /dev/vda3 /dev/vda3 4096 4096 1000 1000 sha256 " + hash + " ab12"
	if got := p.Table("/dev/vda3"); got != want {
		t.Fatalf("table:\n got %s\nwant %s", got, want)
	}
	if p.Sectors() != 8000 {
		t.Fatalf("sectors = %d", p.Sectors())
	}
}

func TestValidate(t *testing.T) {
	for name, p := range map[string]Params{
		"short hash": {RootHash: hash[:10], Salt: "ab", DataBlocks: 1},
		"upper hash": {RootHash: strings.ToUpper(hash), Salt: "ab", DataBlocks: 1},
		"injection":  {RootHash: hash, Salt: "ab 1 restart_on_corruption", DataBlocks: 1},
		"odd salt":   {RootHash: hash, Salt: "abc", DataBlocks: 1},
		"no blocks":  {RootHash: hash, Salt: "ab"},
		"empty salt": {RootHash: hash, DataBlocks: 1},
	} {
		if p.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if (Params{RootHash: hash, Salt: "-", DataBlocks: 1}).Validate() != nil {
		t.Error("rejected no salt (-)")
	}
}

func TestCheckName(t *testing.T) {
	for name, ok := range map[string]bool{
		"castmill-slot-b": true,
		"castmill-":       false,
		"root":            false, // not ours: never removed
		"":                false,
		"castmill-a/b":    false,
		"castmill-a b":    false,
	} {
		if err := checkName(name); (err == nil) != ok {
			t.Errorf("%q: %v", name, err)
		}
	}
}
