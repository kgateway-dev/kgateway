package fsutils_test

import (
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"

	. "github.com/kgateway-dev/kgateway/v2/pkg/utils/fsutils"
)

func TestToTempFile(t *testing.T) {
	g := NewWithT(t)
	content := "test content"
	filename, err := ToTempFile(content)
	g.Expect(err).NotTo(HaveOccurred())
	defer os.Remove(filename)

	data, err := os.ReadFile(filename)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(string(data)).To(Equal(content))
}

func TestIsDirectory(t *testing.T) {
	g := NewWithT(t)
	// Test with a Temporary Directory
	tempDir, err := os.MkdirTemp("", "test")
	g.Expect(err).NotTo(HaveOccurred())
	defer os.RemoveAll(tempDir)

	g.Expect(IsDirectory(tempDir)).To(BeTrue())

	// Test with a non existent directory
	g.Expect(IsDirectory("/testDir")).To(BeFalse())

	// Test with file instead of directory
	f, err := os.CreateTemp("", "test")
	g.Expect(err).NotTo(HaveOccurred())
	defer os.Remove(f.Name())
	g.Expect(IsDirectory(f.Name())).To(BeFalse())
}

func TestMustGetThisDir(t *testing.T) {
	g := NewWithT(t)
	dir := MustGetThisDir()
	g.Expect(dir).NotTo(BeEmpty())
	g.Expect(IsDirectory(dir)).To(BeTrue())
}

func TestGoModPath(t *testing.T) {
	g := NewWithT(t)
	path := GoModPath()
	g.Expect(path).NotTo(BeEmpty())
	g.Expect(filepath.Base(path)).To(Equal("go.mod"))
}

func TestGetModuleRoot(t *testing.T) {
	g := NewWithT(t)
	root := GetModuleRoot()
	g.Expect(root).NotTo(BeEmpty())
	g.Expect(IsDirectory(root)).To(BeTrue())

	// Verify go.mod exists in root
	_, err := os.Stat(filepath.Join(root, "go.mod"))
	g.Expect(err).NotTo(HaveOccurred())
}
