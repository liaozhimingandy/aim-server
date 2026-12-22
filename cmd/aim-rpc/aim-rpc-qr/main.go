package main

import (
	"aim/aim-server/pkg/common/cmd"
	"github.com/aim-im/aim-tools/system/program"
)

func main() {
	if err := cmd.NewQRRpcCmd().Exec(); err != nil {
		program.ExitWithError(err)
	}
}
