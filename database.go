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
		SET merchant_alias_override = (
			SELECT ma.alias
			FROM merchant_aliases ma
			WHERE ma.original = expenses.merchant
		)
		WHERE (merchant_alias_override IS NULL OR TRIM(merchant_alias_override) = '')
			AND EXISTS (
				SELECT 1
				FROM merchant_aliases ma
				WHERE ma.original = expenses.merchant
					AND TRIM(ma.alias) != ''
					AND TRIM(ma.alias) != TRIM(expenses.merchant)
			)
	`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
		UPDATE expenses
		SET category = ?
		WHERE category IS NOT NULL
			AND LOWER(TRIM(category)) = ?
	`, specialCategoryRecurring, legacySpecialCategoryExpected)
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
		DELETE FROM merchant_aliases
	`)
	if err != nil {
		return err
	}

	return nil
}
