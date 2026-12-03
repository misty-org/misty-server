package main

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"

	"github.com/lib/pq"
)

func grantAppRole(ctx context.Context) error {
	values, err := required("DB_USER", "DB_PASSWORD")
	if err != nil {
		return err
	}
	dsn, err := connection()
	if err != nil {
		return err
	}
	database, err := sql.Open("postgres", dsn)
	if err != nil {
		return err
	}
	defer database.Close()
	role := pq.QuoteIdentifier(values["DB_USER"])
	password := pq.QuoteLiteral(values["DB_PASSWORD"])
	attributes := " LOGIN PASSWORD " + password + " NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS"
	var exists bool
	if err := database.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, values["DB_USER"]).Scan(&exists); err != nil {
		return fmt.Errorf("read database roles: %w", err)
	}
	var current string
	if err := database.QueryRowContext(ctx, `SELECT current_database()`).Scan(&current); err != nil {
		return fmt.Errorf("read database name: %w", err)
	}
	var statements []string
	if !exists {
		statements = append(statements, "CREATE ROLE "+role+attributes)
	}
	statements = append(statements,
		"ALTER ROLE "+role+" WITH"+attributes,
		"GRANT CONNECT ON DATABASE "+pq.QuoteIdentifier(current)+" TO "+role,
		"GRANT USAGE ON SCHEMA public TO "+role,
		"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO "+role,
		"GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO "+role,
	)
	for _, statement := range statements {
		if _, err := database.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("grant the application role: %w", err)
		}
	}
	fmt.Println("Database application role synchronized and permissions granted.")
	return nil
}

func connection() (string, error) {
	values, err := required("PGHOST", "PGPORT", "DB_NAME", "DB_MIGRATION_USER", "DB_MIGRATION_PASSWORD")
	if err != nil {
		return "", err
	}
	address := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(values["DB_MIGRATION_USER"], values["DB_MIGRATION_PASSWORD"]),
		Host:   net.JoinHostPort(values["PGHOST"], values["PGPORT"]),
		Path:   "/" + values["DB_NAME"],
	}
	address.RawQuery = url.Values{"sslmode": {"disable"}}.Encode()
	return address.String(), nil
}
