package cmdutils

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"
)

func TestRunCommandOutputToFileFunc(t *testing.T) {
	newCmd := func(t *testing.T) Cmd {
		w := t.Output()
		return Command(context.Background(), "ps").WithStdout(w).WithStderr(w)
	}

	t.Run("runs command to file, if file does exist", func(t *testing.T) {
		g := NewWithT(t)
		f, err := os.CreateTemp("", "cmdutils")
		g.Expect(err).NotTo(HaveOccurred())
		tmpFile := f.Name()
		t.Cleanup(func() { _ = os.RemoveAll(tmpFile) })

		cmdFn := RunCommandOutputToFileFunc(newCmd(t), tmpFile)
		g.Expect(cmdFn()).NotTo(HaveOccurred(), "Can execute the function without an error")

		fileInfo, err := os.Stat(tmpFile)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(fileInfo.Size()).NotTo(BeZero(), "process data was written to file")
	})

	t.Run("runs command to file, if file does NOT exist", func(t *testing.T) {
		g := NewWithT(t)
		tmpFile := filepath.Join(os.TempDir(), "file-does-not-exist.txt")
		t.Cleanup(func() { _ = os.RemoveAll(tmpFile) })

		cmdFn := RunCommandOutputToFileFunc(newCmd(t), tmpFile)
		g.Expect(cmdFn()).NotTo(HaveOccurred(), "Can execute the function without an error")

		fileInfo, err := os.Stat(tmpFile)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(fileInfo.Size()).NotTo(BeZero(), "process data was written to file")
	})
}
