package main

import (
	"os"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

func main() {
	os.Exit(process.RunHTTP(conf.RoleBusinessGateway, wireApp))
}
