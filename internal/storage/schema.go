package storage

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id %[4]s,
	display_name TEXT NOT NULL DEFAULT '',
	locale TEXT NOT NULL,
	credential_revision BIGINT NOT NULL DEFAULT 0,
	credential_save_revision BIGINT NOT NULL DEFAULT 0,
	ratings_enabled BOOLEAN NOT NULL DEFAULT FALSE,
	ratings_znanylekarz BOOLEAN NOT NULL DEFAULT TRUE,
	preferred_city_id INTEGER,
	preferred_city_name TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	role TEXT NOT NULL,
	created_at %[6]s NOT NULL,
	updated_at %[6]s NOT NULL,
	last_seen_at %[6]s NOT NULL
);

CREATE TABLE IF NOT EXISTS doctor_profiles (
	source TEXT NOT NULL,
	slug TEXT NOT NULL,
	profile TEXT NOT NULL,
	expires_at %[6]s NOT NULL,
	PRIMARY KEY (source, slug)
);

CREATE TABLE IF NOT EXISTS invite_codes (
	id %[4]s,
	code_hash TEXT NOT NULL UNIQUE,
	created_by_user_id %[5]s NOT NULL,
	max_uses INTEGER NOT NULL,
	used_count INTEGER NOT NULL DEFAULT 0,
	expires_at %[6]s,
	disabled_at %[6]s,
	created_at %[6]s NOT NULL
);

CREATE TABLE IF NOT EXISTS luxmed_accounts (
	id %[4]s,
	user_id %[5]s NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
	login TEXT NOT NULL,
	encrypted_password TEXT NOT NULL,
	use_saved_login BOOLEAN NOT NULL DEFAULT FALSE,
	encrypted_session_data TEXT NOT NULL DEFAULT '',
	session_expires_at %[6]s,
	last_login_at %[6]s,
	last_login_error TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS luxmed_access (
	user_id %[5]s PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	status TEXT NOT NULL,
	confirmed_unix BIGINT,
	requires_terms BOOLEAN NOT NULL DEFAULT FALSE
);

CREATE TABLE IF NOT EXISTS luxmed_reconnect (
	user_id %[5]s PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	episode_id TEXT NOT NULL,
	notified BOOLEAN NOT NULL DEFAULT FALSE
);

CREATE TABLE IF NOT EXISTS luxmed_reconnect_unsent (
	user_id %[5]s NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	claim_id TEXT NOT NULL,
	retry_at %[6]s NOT NULL,
	PRIMARY KEY (user_id, claim_id)
);

CREATE TABLE IF NOT EXISTS luxmed_reconnect_delivery (
	user_id %[5]s PRIMARY KEY REFERENCES luxmed_reconnect(user_id) ON DELETE CASCADE,
	attempts INTEGER NOT NULL,
	claim_id TEXT NOT NULL DEFAULT '',
	forbidden_failures INTEGER NOT NULL DEFAULT 0,
	last_failure_forbidden BOOLEAN NOT NULL DEFAULT FALSE,
	retry_at %[6]s
);

CREATE TABLE IF NOT EXISTS luxmed_search_cooldown (
	user_id %[5]s PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	started_at %[6]s NOT NULL
);

CREATE TABLE IF NOT EXISTS watches (
	id %[4]s,
	user_id %[5]s NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	auto_book BOOLEAN NOT NULL DEFAULT FALSE,
	config_version BIGINT NOT NULL DEFAULT 1 CHECK (config_version > 0),
	status TEXT NOT NULL CHECK (status IN ('%[1]s','%[2]s','%[3]s')),
	city_id INTEGER NOT NULL,
	city_name TEXT NOT NULL,
	service_id INTEGER NOT NULL,
	service_name TEXT NOT NULL,
	doctor_id INTEGER,
	doctor_name TEXT NOT NULL DEFAULT '',
	doctor_mode TEXT NOT NULL,
	doctor_rules TEXT NOT NULL DEFAULT '{}',
	facility_mode TEXT NOT NULL,
	facility_ids TEXT NOT NULL DEFAULT '[]',
	facility_names TEXT NOT NULL DEFAULT '[]',
	date_from %[6]s,
	date_to %[6]s,
	next_days INTEGER NOT NULL DEFAULT 14,
	time_windows TEXT NOT NULL DEFAULT '[]',
	check_interval_seconds INTEGER NOT NULL,
	last_checked_at %[6]s,
	last_success_at %[6]s,
	last_error TEXT NOT NULL DEFAULT '',
	created_at %[6]s NOT NULL,
	updated_at %[6]s NOT NULL
);

CREATE TABLE IF NOT EXISTS appointment_history (
	id %[4]s,
	watch_id %[5]s NOT NULL REFERENCES watches(id) ON DELETE CASCADE,
	external_id TEXT NOT NULL DEFAULT '',
	fingerprint TEXT NOT NULL,
	date_time %[6]s NOT NULL,
	service_id INTEGER NOT NULL,
	service_name TEXT NOT NULL,
	doctor_id INTEGER NOT NULL DEFAULT 0,
	doctor_name TEXT NOT NULL DEFAULT '',
	facility_id INTEGER NOT NULL DEFAULT 0,
	facility_name TEXT NOT NULL DEFAULT '',
	address TEXT NOT NULL DEFAULT '',
	city_id INTEGER NOT NULL DEFAULT 0,
	city_name TEXT NOT NULL DEFAULT '',
	booking_url TEXT NOT NULL DEFAULT '',
	first_seen_at %[6]s NOT NULL,
	last_seen_at %[6]s NOT NULL,
	last_notified_at %[6]s,
	seen_count INTEGER NOT NULL DEFAULT 1,
	status TEXT NOT NULL,
	raw_payload TEXT NOT NULL DEFAULT '',
	UNIQUE(watch_id, fingerprint)
);

CREATE TABLE IF NOT EXISTS bookings (
	id %[4]s,
	watch_version BIGINT NOT NULL,
	attempt_key TEXT NOT NULL UNIQUE,
	user_id %[5]s NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	watch_id %[5]s NOT NULL REFERENCES watches(id),
	slot_id %[5]s NOT NULL,
	fingerprint TEXT NOT NULL,
	date_time %[6]s NOT NULL,
	service TEXT NOT NULL,
	doctor TEXT NOT NULL,
	place TEXT NOT NULL,
	automatic BOOLEAN NOT NULL,
	provider_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL CHECK (status IN ('pending','unknown','confirmed')),
	reminders BOOLEAN NOT NULL DEFAULT FALSE,
	UNIQUE (user_id, fingerprint)
);

CREATE TABLE IF NOT EXISTS booking_exclusions (
	user_id %[5]s NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	fingerprint TEXT NOT NULL,
	date_time %[6]s NOT NULL,
	requires_portal BOOLEAN NOT NULL,
	PRIMARY KEY (user_id, fingerprint)
);

CREATE TABLE IF NOT EXISTS booking_messages (
	booking_id %[5]s NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
	kind TEXT NOT NULL,
	due_at %[6]s NOT NULL,
	claim_until %[6]s,
	sent BOOLEAN NOT NULL DEFAULT FALSE,
	PRIMARY KEY (booking_id, kind)
);

CREATE TABLE IF NOT EXISTS luxmed_cities (
	listed BOOLEAN NOT NULL DEFAULT TRUE,
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	updated_at %[6]s NOT NULL
);

CREATE TABLE IF NOT EXISTS luxmed_procedures (
	id INTEGER NOT NULL,
	city_id INTEGER NOT NULL,
	city_name TEXT NOT NULL,
	name TEXT NOT NULL,
	is_recent BOOLEAN NOT NULL DEFAULT FALSE,
	updated_at %[6]s NOT NULL,
	PRIMARY KEY (id, city_id)
);

CREATE TABLE IF NOT EXISTS luxmed_facilities (
	id INTEGER NOT NULL,
	city_id INTEGER NOT NULL,
	city_name TEXT NOT NULL,
	procedure_id INTEGER NOT NULL,
	name TEXT NOT NULL,
	address TEXT NOT NULL DEFAULT '',
	updated_at %[6]s NOT NULL,
	PRIMARY KEY (id, city_id, procedure_id)
);

CREATE TABLE IF NOT EXISTS favorite_facilities (
	user_id %[5]s NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	city_id INTEGER NOT NULL,
	procedure_id INTEGER NOT NULL,
	facility_id INTEGER NOT NULL,
	facility_name TEXT NOT NULL,
	last_used_at %[6]s NOT NULL,
	PRIMARY KEY (user_id, city_id, procedure_id, facility_id)
);

CREATE INDEX IF NOT EXISTS idx_booking_messages_due ON booking_messages(due_at, booking_id, kind) WHERE sent=FALSE;
CREATE INDEX IF NOT EXISTS idx_watches_due ON watches(status, last_checked_at);
CREATE INDEX IF NOT EXISTS idx_history_watch ON appointment_history(watch_id, date_time);
CREATE INDEX IF NOT EXISTS idx_luxmed_procedures_search ON luxmed_procedures(city_id, name);
CREATE INDEX IF NOT EXISTS idx_luxmed_facilities_lookup ON luxmed_facilities(city_id, procedure_id, name);
`

// An accepted Telegram message belongs to one chat and one availability
// generation. Numeric message IDs are only unique within the chat.
const notificationSchema = `
CREATE TABLE IF NOT EXISTS notification_history (
	id %[4]s,
	watch_id %[5]s NOT NULL REFERENCES watches(id) ON DELETE CASCADE,
	appointment_history_id %[5]s NOT NULL REFERENCES appointment_history(id) ON DELETE CASCADE,
	appointment_fingerprint TEXT NOT NULL,
	destination_id %[5]s REFERENCES destinations(id) ON DELETE CASCADE,
	destination_revision BIGINT,
	config_version BIGINT NOT NULL,
	credential_revision BIGINT NOT NULL,
	sent_at %[6]s NOT NULL,
	message_id INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL,
	error TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_notifications_fingerprint ON notification_history(watch_id, appointment_fingerprint, sent_at);
`
