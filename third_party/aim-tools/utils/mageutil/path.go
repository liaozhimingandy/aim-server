package mageutil

import (
	"fmt"
	"os"
	"path/filepath"
)

var (
	AIMRoot               string
	AIMOutputConfig       string
	AIMOutput             string
	AIMOutputTools        string
	AIMOutputTmp          string
	AIMOutputLogs         string
	AIMOutputBin          string
	AIMOutputBinPath      string
	AIMOutputBinToolPath  string
	AIMInitErrLogFile     string
	AIMInitLogFile        string
	AIMOutputHostBin      string
	AIMOutputHostBinTools string
)

func init() {
	currentDir, err := os.Getwd()
	if err != nil {
		panic("Error getting current directory: " + err.Error())
	}

	AIMRoot = currentDir

	AIMOutputConfig = filepath.Join(AIMRoot, "config") + string(filepath.Separator)
	AIMOutput = filepath.Join(AIMRoot, "_output") + string(filepath.Separator)

	AIMOutputTools = filepath.Join(AIMOutput, "tools") + string(filepath.Separator)
	AIMOutputTmp = filepath.Join(AIMOutput, "tmp") + string(filepath.Separator)
	AIMOutputLogs = filepath.Join(AIMOutput, "logs") + string(filepath.Separator)
	AIMOutputBin = filepath.Join(AIMOutput, "bin") + string(filepath.Separator)

	AIMOutputBinPath = filepath.Join(AIMOutputBin, "platforms") + string(filepath.Separator)
	AIMOutputBinToolPath = filepath.Join(AIMOutputBin, "tools") + string(filepath.Separator)

	AIMInitErrLogFile = filepath.Join(AIMOutputLogs, "aim-init-err.log")
	AIMInitLogFile = filepath.Join(AIMOutputLogs, "aim-init.log")

	AIMOutputHostBin = filepath.Join(AIMOutputBinPath, OsArch()) + string(filepath.Separator)
	AIMOutputHostBinTools = filepath.Join(AIMOutputBinToolPath, OsArch()) + string(filepath.Separator)

	dirs := []string{
		AIMOutputConfig,
		AIMOutput,
		AIMOutputTools,
		AIMOutputTmp,
		AIMOutputLogs,
		AIMOutputBin,
		AIMOutputBinPath,
		AIMOutputBinToolPath,
		AIMOutputHostBin,
		AIMOutputHostBinTools,
	}

	for _, dir := range dirs {
		createDirIfNotExist(dir)
	}
}

func createDirIfNotExist(dir string) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Printf("Failed to create directory %s: %v\n", dir, err)
		os.Exit(1)
	}
}

// GetBinFullPath constructs and returns the full path for the given binary name.
func GetBinFullPath(binName string) string {
	binFullPath := filepath.Join(AIMOutputHostBin, binName)
	return binFullPath
}

// GetToolFullPath constructs and returns the full path for the given tool name.
func GetToolFullPath(toolName string) string {
	toolFullPath := filepath.Join(AIMOutputHostBinTools, toolName)
	return toolFullPath
}
