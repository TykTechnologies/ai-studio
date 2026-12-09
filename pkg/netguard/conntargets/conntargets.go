// Package conntargets reads the hosts a datasource's connection string
// names, for netguard.ExemptionFor. It is its own package so that callers
// which only compare hosts (the services' internal-host checks) do not pull
// in the vector store clients of data_session, and with them their modules
// into every module that imports services.
package conntargets

import (
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Of returns the targets (netguard.ExemptionFor) of a datasource's
// connection string: the hosts of a Postgres DSN (URL or key=value form,
// fallbacks included), else the string itself.
func Of(conn string) []string {
	if !strings.Contains(conn, "://") || isPostgresURL(conn) {
		if cfg, err := pgconn.ParseConfig(conn); err == nil {
			hosts := []string{cfg.Host}
			for _, fb := range cfg.Fallbacks {
				hosts = append(hosts, fb.Host)
			}
			return hosts
		}
	}
	return []string{conn}
}

func isPostgresURL(s string) bool {
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}
