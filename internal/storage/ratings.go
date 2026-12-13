package storage

import (
	"context"
	"time"
)

func (db *DB) DoctorProfile(ctx context.Context, source, slug string, now time.Time) (string, error) {
	var profile string
	err := db.sql.QueryRowContext(ctx, `SELECT profile FROM doctor_profiles WHERE source=$1 AND slug=$2 AND `+
		db.dateTimeSQL("expires_at")+` > `+db.dateTimeSQL("$3"), source, slug, now.UTC()).Scan(&profile)
	return profile, err
}

func (db *DB) SaveDoctorProfile(ctx context.Context, source, slug, profile string, expires time.Time) error {
	_, err := db.sql.ExecContext(ctx, `INSERT INTO doctor_profiles (source,slug,profile,expires_at)
		VALUES ($1,$2,$3,$4) ON CONFLICT(source,slug) DO UPDATE SET profile=excluded.profile, expires_at=excluded.expires_at`,
		source, slug, profile, expires.UTC())
	return err
}
