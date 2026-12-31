package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"

	"github.com/lib/pq"
)

// Bytes is raw bytes for a bytea column. Any other []byte, such as JSON, is sent as text.
type Bytes []byte

// connector opens connections that send a statement and its values in one trip, and a transaction's start together with its
// settings. Otherwise each takes two, and a request makes many.
type connector struct{ driver.Connector }

// Open gives connections that carry a transaction's settings, which the database's own access rules read. A connection
// opened any other way is nobody to them.
func Open(dsn string) (*sql.DB, error) {
	connector, err := newConnector(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(connector), nil
}

func newConnector(dsn string) (driver.Connector, error) {
	config, err := pq.NewConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.BinaryParameters = true
	inner, err := pq.NewConnectorConfig(config)
	if err != nil {
		return nil, err
	}
	return connector{inner}, nil
}

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	inner, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	full, ok := inner.(postgresConn)
	if !ok {
		_ = inner.Close()
		return nil, errors.New("the database driver changed: its connection misses something this server needs")
	}
	return &conn{full}, nil
}

type postgresConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.NamedValueChecker
	driver.Pinger
	driver.SessionResetter
	driver.Validator
	driver.Tx
}

type conn struct{ postgresConn }

func (c *conn) CheckNamedValue(value *driver.NamedValue) error {
	if raw, ok := value.Value.(Bytes); ok {
		value.Value = []byte(raw)
		return nil
	}
	err := c.postgresConn.CheckNamedValue(value)
	if errors.Is(err, driver.ErrSkip) {
		value.Value, err = driver.DefaultParameterConverter.ConvertValue(value.Value)
	}
	if raw, ok := value.Value.([]byte); ok && raw != nil {
		value.Value = string(raw)
	}
	return err
}

type settingsKey struct{}

func (c *conn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	settings, _ := ctx.Value(settingsKey{}).(map[string]string)
	if len(settings) == 0 {
		return c.postgresConn.BeginTx(ctx, options)
	}
	if _, err := c.ExecContext(ctx, "BEGIN;"+localSettings(settings), nil); err != nil {
		// The connection goes back to the pool, so nothing may stay open on it.
		_ = c.Rollback()
		return nil, err
	}
	return c.postgresConn, nil
}

func localSettings(settings map[string]string) string {
	var out strings.Builder
	for name, value := range settings {
		out.WriteString("SET LOCAL " + name + "=" + pq.QuoteLiteral(value) + ";")
	}
	return out.String()
}
