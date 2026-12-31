package main

// Use the sqlite3 CLI on the persistent agent filesystem.
// Only supports this application's static statements and single TEXT result column.
import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

const driverName = "sqlite-cli"

type cliDriver struct{}
type cliConn string
type record struct{ Data string }
type records []record

func init()                                             { sql.Register(driverName, cliDriver{}) }
func (cliDriver) Open(path string) (driver.Conn, error) { return cliConn(path), nil }
func (cliConn) Close() error                            { return nil }
func (cliConn) Begin() (driver.Tx, error)               { return nil, driver.ErrSkip }
func (cliConn) Prepare(string) (driver.Stmt, error)     { return nil, driver.ErrSkip }
func (c cliConn) call(ctx context.Context, q string, args []driver.NamedValue) ([]byte, error) {
	parts := strings.Split(q, "?")
	if len(parts) != len(args)+1 {
		return nil, fmt.Errorf("bind count")
	}
	var b strings.Builder
	b.WriteString(parts[0])
	for i, arg := range args {
		s, ok := arg.Value.(string)
		if !ok {
			return nil, fmt.Errorf("expected text parameter")
		}
		b.WriteString("CAST(X'" + hex.EncodeToString([]byte(s)) + "' AS TEXT)")
		b.WriteString(parts[i+1])
	}
	cmd := exec.CommandContext(ctx, "sqlite3", "-init", "/dev/null", "-batch", "-bail", "-json", "-cmd", ".timeout 5000", string(c))
	cmd.Stdin = strings.NewReader(b.String() + ";\n")
	return cmd.Output()
}
func (c cliConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	_, err := c.call(ctx, q, args)
	return driver.RowsAffected(0), err
}
func (c cliConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	raw, err := c.call(ctx, q, args)
	if err != nil {
		return nil, err
	}
	var rows records
	if len(raw) > 0 {
		err = json.Unmarshal(raw, &rows)
	}
	return &rows, err
}
func (*records) Columns() []string { return []string{"data"} }
func (*records) Close() error      { return nil }
func (r *records) Next(vals []driver.Value) error {
	if len(*r) == 0 {
		return io.EOF
	}
	vals[0] = (*r)[0].Data
	*r = (*r)[1:]
	return nil
}
