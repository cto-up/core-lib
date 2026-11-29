package util

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/rs/zerolog"
	"gopkg.in/natefinch/lumberjack.v2"
)

// PrepareFolders creates the log folder and the folder of a file:// file
// folder URL when set, mode 0750. The host passes its LOG_FOLDER and
// FILE_FOLDER_URL; the library never reads the environment. TMPDIR is not
// created here: the Go toolchain needs it before main runs.
func PrepareFolders(logFolder, fileFolderURL string) error {
	dirs := []string{logFolder}
	if v, ok := strings.CutPrefix(fileFolderURL, "file://"); ok {
		dirs = append(dirs, v)
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o750); err != nil { // #nosec G703 -- operator config passed by the host, never request input
			return fmt.Errorf("cannot create folder %s: %w", dir, err)
		}
	}
	return nil
}

// NewLogWriter writes to stdout and, when logFolder is set, to a rotated
// <logFolder>/<instance>.log (main.log without an instance name).
func NewLogWriter(logFolder, instanceName string) (zerolog.LevelWriter, io.Closer) {
	if logFolder == "" {
		return zerolog.MultiLevelWriter(os.Stdout), io.NopCloser(nil)
	}
	if instanceName == "" {
		instanceName = "main"
	}
	logFile := &lumberjack.Logger{
		Filename:   filepath.Join(logFolder, instanceName+".log"),
		MaxSize:    10, // MB before rotation
		MaxBackups: 5,
		MaxAge:     30, // days
		Compress:   true,
	}
	return zerolog.MultiLevelWriter(logFile, os.Stdout), logFile
}
