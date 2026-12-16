package mageutil

import (
	"fmt"
	"os"
	"path/filepath"
)

var (
	AimRoot               string
	AimOutputConfig       string
	AimK8sConfig          string
	AimOutput             string
	AimOutputTools        string
	AimOutputTmp          string
	AimOutputLogs         string
	AimOutputBin          string
	AimOutputBinPath      string
	AimOutputBinToolPath  string
	AimInitErrLogFile     string
	AimInitLogFile        string
	AimOutputHostBin      string
	AimOutputHostBinTools string
)

const (
	MountConfigFilePath = "CONFIG_PATH"
	DeploymentType      = "DEPLOYMENT_TYPE"
	KUBERNETES          = "kubernetes"
)

func init() {
	currentDir, err := os.Getwd()
	if err != nil {
		panic("Error getting current directory: " + err.Error())
	}

	AimRoot = currentDir

	if os.Getenv(DeploymentType) == KUBERNETES {
		kconfigPath := "/"
		AimK8sConfig = filepath.Join(kconfigPath, "config") + string(filepath.Separator)
	}

	AimOutputConfig = filepath.Join(AimRoot, "config") + string(filepath.Separator)
	AimOutput = filepath.Join(AimRoot, "_output") + string(filepath.Separator)

	AimOutputTools = filepath.Join(AimOutput, "tools") + string(filepath.Separator)
	AimOutputTmp = filepath.Join(AimOutput, "tmp") + string(filepath.Separator)
	AimOutputLogs = filepath.Join(AimOutput, "logs") + string(filepath.Separator)
	AimOutputBin = filepath.Join(AimOutput, "bin") + string(filepath.Separator)

	AimOutputBinPath = filepath.Join(AimOutputBin, "platforms") + string(filepath.Separator)
	AimOutputBinToolPath = filepath.Join(AimOutputBin, "tools") + string(filepath.Separator)

	AimInitErrLogFile = filepath.Join(AimOutputLogs, "aim-init-err.log")
	AimInitLogFile = filepath.Join(AimOutputLogs, "aim-init.log")

	AimOutputHostBin = filepath.Join(AimOutputBinPath, OsArch()) + string(filepath.Separator)
	AimOutputHostBinTools = filepath.Join(AimOutputBinToolPath, OsArch()) + string(filepath.Separator)

	dirs := []string{
		AimOutputConfig,
		AimOutput,
		AimOutputTools,
		AimOutputTmp,
		AimOutputLogs,
		AimOutputBin,
		AimOutputBinPath,
		AimOutputBinToolPath,
		AimOutputHostBin,
		AimOutputHostBinTools,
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
	binFullPath := filepath.Join(AimOutputHostBin, binName)
	return binFullPath
}

// GetToolFullPath constructs and returns the full path for the given tool name.
func GetToolFullPath(toolName string) string {
	toolFullPath := filepath.Join(AimOutputHostBinTools, toolName)
	return toolFullPath
}
