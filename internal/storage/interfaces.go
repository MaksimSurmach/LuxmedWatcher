package storage

import "context"

const interfaceSchema = `
CREATE TABLE interface_settings (
 name TEXT PRIMARY KEY,
 enabled INTEGER NOT NULL CHECK (enabled IN (0,1))
);
`

func (db *DB) InterfaceSettings(ctx context.Context) (map[string]bool, error) {
	rows, err := db.sql.QueryContext(ctx, "SELECT name,enabled FROM interface_settings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	settings := map[string]bool{}
	for rows.Next() {
		var name string
		var enabled int
		if err := rows.Scan(&name, &enabled); err != nil {
			return nil, err
		}
		settings[name] = enabled == 1
	}
	return settings, rows.Err()
}

func (db *DB) SaveInterfaceSetting(ctx context.Context, name string, enabled bool) error {
	value := 0
	if enabled {
		value = 1
	}
	_, err := db.sql.ExecContext(ctx, "INSERT INTO interface_settings(name,enabled) VALUES($1,$2) ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled", name, value)
	return err
}
