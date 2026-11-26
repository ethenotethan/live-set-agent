package db

import (
	"fmt"
	"net"
	"os"
	"path/filepath"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
)

// StartEmbedded runs a private Postgres out of dir, for local use and tests, so nothing has to be
// installed. It returns the connection URL and a function that stops it.
func StartEmbedded(dir string) (string, func() error, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return "", nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0") // any free port
	if err != nil {
		return "", nil, err
	}
	port := uint32(listener.Addr().(*net.TCPAddr).Port)
	listener.Close()

	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V18).
		Port(port).
		Username("postgres").Password("postgres").Database("liveset").
		RuntimePath(filepath.Join(abs, "runtime")).
		DataPath(filepath.Join(abs, "pgdata")).
		BinariesPath(filepath.Join(abs, "bin")).
		Logger(nil))
	if err := pg.Start(); err != nil {
		return "", nil, fmt.Errorf("start local postgres: %w", err)
	}
	url := fmt.Sprintf("postgres://postgres:postgres@127.0.0.1:%d/liveset?sslmode=disable", port)
	return url, pg.Stop, nil
}
