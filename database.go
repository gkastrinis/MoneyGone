package main

import (
	"database/sql"
	"os"
	_ "modernc.org/sqlite"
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
			category TEXT
		);

		CREATE TABLE IF NOT EXISTS merchant_aliases (
			original TEXT PRIMARY KEY,
			alias TEXT NOT NULL
		);
	`)

	return err
}
