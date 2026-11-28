package main

import (
	"database/sql"
	_ "modernc.org/sqlite"
	"os"
	"strings"
)

var db *sql.DB

func InitDB() error {
	if err := os.MkdirAll("data", 0755); err != nil {
		return err
	}

	var err error

	db, err = sql.Open("sqlite", "data/expenses.db")
	if err != nil {
		return err
	}

	if err := db.Ping(); err != nil {
		return err
	}

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS expenses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			date TEXT NOT NULL,
			merchant TEXT NOT NULL,
			amount REAL NOT NULL,
			category TEXT,
			merchant_alias_override TEXT
		);

		CREATE TABLE IF NOT EXISTS merchant_aliases (
			original TEXT PRIMARY KEY,
			alias TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS app_settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS categories (
			name TEXT PRIMARY KEY,
			is_system INTEGER NOT NULL DEFAULT 0,
			is_user_created INTEGER NOT NULL DEFAULT 0,
			created_month TEXT,
			empty_since TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
	`)

	if err != nil {
		return err
	}

	_, err = db.Exec(`
		ALTER TABLE categories
		ADD COLUMN is_user_created INTEGER NOT NULL DEFAULT 0
	`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return err
	}

	_, err = db.Exec(`
		ALTER TABLE categories
		ADD COLUMN created_month TEXT
	`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return err
	}

	_, err = db.Exec(`
		UPDATE categories
		SET created_month = NULL
		WHERE LOWER(TRIM(name)) = 'budget'
			OR LOWER(TRIM(name)) = 'uncategorized'
			OR SUBSTR(LTRIM(name), 1, 1) = '*'
	`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
		UPDATE categories
		SET created_month = CASE
			WHEN is_user_created = 1 THEN SUBSTR(created_at, 1, 7)
			ELSE COALESCE(
				(
					SELECT MIN(SUBSTR(e.date, 7, 4) || '-' || SUBSTR(e.date, 4, 2))
					FROM expenses e
					WHERE e.category IS NOT NULL
						AND LOWER(TRIM(e.category)) = LOWER(TRIM(categories.name))
						AND LENGTH(TRIM(e.date)) = 10
						AND SUBSTR(e.date, 3, 1) = '/'
						AND SUBSTR(e.date, 6, 1) = '/'
				),
				SUBSTR(created_at, 1, 7)
			)
		END
		WHERE created_month IS NULL
			AND LOWER(TRIM(name)) != 'budget'
			AND LOWER(TRIM(name)) != 'uncategorized'
			AND SUBSTR(LTRIM(name), 1, 1) != '*'
	`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
		ALTER TABLE expenses
		ADD COLUMN merchant_alias_override TEXT
	`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return err
	}

	_, err = db.Exec(`
		UPDATE expenses
		SET category = ?
		WHERE category IS NOT NULL
			AND LOWER(TRIM(category)) = ?
	`, "recurring", legacySpecialCategoryExpected)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
		UPDATE categories
		SET is_system = 0
		WHERE LOWER(TRIM(name)) = 'recurring'
	`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
		UPDATE expenses
		SET merchant = UPPER(TRIM(merchant))
		WHERE merchant IS NOT NULL
			AND TRIM(merchant) != ''
			AND merchant != UPPER(TRIM(merchant))
	`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
		UPDATE expenses
		SET merchant_alias_override = UPPER(TRIM(merchant_alias_override))
		WHERE merchant_alias_override IS NOT NULL
			AND TRIM(merchant_alias_override) != ''
			AND merchant_alias_override != UPPER(TRIM(merchant_alias_override))
	`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
		INSERT OR IGNORE INTO app_settings (key, value)
		VALUES
			(?, ?)
	`,
		settingCategoryLabelBudget, specialCategoryBudgetDefaultLabel,
	)
	if err != nil {
		return err
	}

	rows, err := db.Query(`
		SELECT key, value
		FROM app_settings
		WHERE key = ?
	`, settingCategoryLabelBudget)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var key string
		var value string

		if err := rows.Scan(&key, &value); err != nil {
			return err
		}

		switch key {
		case settingCategoryLabelBudget:
			setSpecialCategoryDisplayLabel(specialCategoryBudget, value)
		}
	}

	if err := rows.Err(); err != nil {
		return err
	}

	if err := syncAndGarbageCollectCategories(); err != nil {
		return err
	}

	return nil
}
