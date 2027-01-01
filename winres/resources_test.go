package winres

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"os/exec"
	"path/filepath"
	"testing"
	"unicode/utf16"
)

func TestWindowsResources(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arm     string
		machine uint16
	}{
		{"amd64", "-arm=false", pe.IMAGE_FILE_MACHINE_AMD64},
		{"arm64", "-arm=true", pe.IMAGE_FILE_MACHINE_ARM64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "resource.syso")
			cmd := exec.Command("go", "tool", "goversioninfo", "-64", tc.arm,
				"-file-version=1.2.3-SNAPSHOT-test", "-product-version=1.2.3-SNAPSHOT-test",
				"-ver-major=1", "-ver-minor=2", "-ver-patch=3",
				"-product-ver-major=1", "-product-ver-minor=2", "-product-ver-patch=3",
				"-o", output, "winres/versioninfo.json")
			cmd.Dir = ".."
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("generate resources: %v\n%s", err, out)
			}
			file, err := pe.Open(output)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if file.Machine != tc.machine {
				t.Fatalf("machine = %#x, want %#x", file.Machine, tc.machine)
			}
			section := file.Section(".rsrc")
			if section == nil {
				t.Fatal("missing resource section")
			}
			data, err := section.Data()
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{
				"1.2.3-SNAPSHOT-test", "Camalot Designs",
				"ironstate is a tool for managing infrastructure as code.",
				"Copyright \u00a9 2026 Ryan Conrad", "ironstate",
			} {
				encoded := make([]byte, 0, len(text)*2)
				for _, c := range utf16.Encode([]rune(text)) {
					encoded = binary.LittleEndian.AppendUint16(encoded, c)
				}
				if !bytes.Contains(data, encoded) {
					t.Errorf("missing version string %q", text)
				}
			}
			fixed := bytes.Index(data, []byte{0xbd, 0x04, 0xef, 0xfe})
			if fixed < 0 || len(data)-fixed < 24 {
				t.Fatal("missing fixed version info")
			}
			for _, offset := range []int{8, 16} {
				if ms, ls := binary.LittleEndian.Uint32(data[fixed+offset:]), binary.LittleEndian.Uint32(data[fixed+offset+4:]); ms != 1<<16|2 || ls != 3<<16 {
					t.Errorf("fixed version = %#x, %#x; want 1.2.3.0", ms, ls)
				}
			}
			if !bytes.Contains(data, []byte(`<requestedExecutionLevel level="asInvoker" uiAccess="false"/>`)) ||
				!bytes.Contains(data, []byte(`<dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">system</dpiAwareness>`)) {
				t.Error("missing application manifest settings")
			}
			if !bytes.Contains(data, []byte{0, 0, 1, 0, 5, 0}) {
				t.Error("missing five-size icon group")
			}
		})
	}
}
