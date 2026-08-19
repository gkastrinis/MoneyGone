package main

import (
	"bufio"
	"database/sql"
	"encoding/csv"
	"html/template"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var templateFuncs = template.FuncMap{
	"isNegative": func(amount float64) bool {
		return amount < 0
	},
}

var (
	indexTemplate = template.Must(
		template.ParseFiles("templates/index.html"),
	)

	expensesTemplate = template.Must(
		template.New("expenses.html").
			Funcs(templateFuncs).
			ParseFiles("templates/expenses.html"),
	)

	inlineEditTemplate = template.Must(
		template.ParseFiles("templates/inline_edit.html"),
	)

	categoryGroupEditTemplate = template.Must(
		template.ParseFiles("templates/category_group_edit.html"),
	)
)

func Home(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := indexTemplate.Execute(w, nil); err != nil {
		log.Printf("render index: %v", err)
	}
}

func Expenses(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		listExpenses(w, r)

	case http.MethodPost:
		addExpense(w, r)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func listExpenses(w http.ResponseWriter, r *http.Request) {
	month := r.URL.Query().Get("month")

	if month == "" {
		month = time.Now().Format("2006-01")
	}

	log.Printf("Loading expenses for %s", month)

	rows, err := db.Query(`
		SELECT
			e.id,
			e.date,
			e.merchant,
			COALESCE(ma.alias, ''),
			e.amount,
			COALESCE(e.category, '')
		FROM expenses e
		LEFT JOIN merchant_aliases ma
			ON e.merchant = ma.original
		WHERE
			substr(e.date, 7, 4) || '-' ||
			substr(e.date, 4, 2)
			= ?
		ORDER BY e.date DESC, e.id DESC
	`, month)

	if err != nil {
		http.Error(w, "Failed to load expenses", http.StatusInternalServerError)
		log.Printf("query expenses: %v", err)
		return
	}

	defer rows.Close()

	var expenses []Expense

	for rows.Next() {
		var expense Expense

		if err := rows.Scan(
			&expense.ID,
			&expense.Date,
			&expense.Merchant,
			&expense.Alias,
			&expense.Amount,
			&expense.Category,
		); err != nil {
			log.Printf("scan expense: %v", err)
			continue
		}

		expenses = append(expenses, expense)
	}

	if err := rows.Err(); err != nil {
		log.Printf("rows: %v", err)
	}

	log.Printf("Loaded %d expenses for %s", len(expenses), month)

	groups := GroupExpenses(expenses)

	t, err := time.Parse("2006-01", month)
	if err != nil {
		http.Error(w, "Invalid month", http.StatusBadRequest)
		return
	}

	data := ExpensesPageData{
		CurrentMonth:  t.Format("January 2006"),
		PreviousMonth: t.AddDate(0, -1, 0).Format("2006-01"),
		NextMonth:     t.AddDate(0, 1, 0).Format("2006-01"),
		Groups:        groups,
	}

	if err := expensesTemplate.Execute(w, data); err != nil {
		log.Printf("render expenses: %v", err)
	}
}

func addExpense(w http.ResponseWriter, r *http.Request) {
	merchant := r.FormValue("merchant")
	amountString := r.FormValue("amount")

	if merchant == "" {
		http.Error(w, "Merchant is required", http.StatusBadRequest)
		return
	}

	amount, err := strconv.ParseFloat(amountString, 64)
	if err != nil {
		http.Error(w, "Invalid amount", http.StatusBadRequest)
		return
	}

	if amount <= 0 {
		http.Error(w, "Amount must be greater than zero", http.StatusBadRequest)
		return
	}

	_, err = db.Exec(`
		INSERT INTO expenses (merchant, amount)
		VALUES (?, ?)
	`, merchant, amount)

	if err != nil {
		http.Error(w, "Failed to save expense", http.StatusInternalServerError)
		log.Printf("insert expense: %v", err)
		return
	}

	// Return the updated list.
	listExpenses(w, r)
}

func ImportCSV(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "Failed to read uploaded file", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// -------------------------------------------------
	// Discard the first physical line.
	// We don't try to parse the header at all.
	// -------------------------------------------------

	buffered := bufio.NewReader(file)

	_, err = buffered.ReadString('\n')
	if err != nil && err != io.EOF {
		http.Error(w, "Failed to skip CSV header", http.StatusBadRequest)
		return
	}

	if err == io.EOF {
		http.Error(w, "CSV contains no transactions", http.StatusBadRequest)
		return
	}

	// -------------------------------------------------
	// Parse the remaining lines as CSV
	// -------------------------------------------------

	reader := csv.NewReader(buffered)

	reader.Comma = ';'
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = true

	// -------------------------------------------------
	// Database transaction
	// -------------------------------------------------

	tx, err := db.Begin()
	if err != nil {
		http.Error(
			w,
			"Failed to start database transaction",
			http.StatusInternalServerError,
		)
		return
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`
		INSERT INTO expenses (
			date,
			merchant,
			amount
		)
		VALUES (?, ?, ?)
	`)
	if err != nil {
		http.Error(
			w,
			"Failed to prepare import",
			http.StatusInternalServerError,
		)
		return
	}
	defer stmt.Close()

	imported := 0
	lineNumber := 1

	// -------------------------------------------------
	// Read transactions
	// -------------------------------------------------

	for {
		record, err := reader.Read()

		if err == io.EOF {
			break
		}

		lineNumber++

		if err != nil {
			log.Printf(
				"Skipping malformed CSV line %d: %v",
				lineNumber,
				err,
			)
			continue
		}

		if len(record) < 4 {
			log.Printf(
				"Skipping line %d: only %d columns",
				lineNumber,
				len(record),
			)
			continue
		}

		// Column 1: ignored
		// Column 2: date
		// Column 3: merchant
		// Column 4: amount
		// Column 5: ignored
		// Column 6: ignored

		date := strings.TrimSpace(record[1])
		merchant := strings.TrimSpace(record[2])
		amountString := strings.TrimSpace(record[3])

		if date == "" || merchant == "" || amountString == "" {
			continue
		}

		// European number format:
		//
		// -3,40    -> -3.40
		// 1.936,82 -> 1936.82

		amountString = strings.ReplaceAll(amountString, ".", "")
		amountString = strings.ReplaceAll(amountString, ",", ".")

		amount, err := strconv.ParseFloat(amountString, 64)
		if err != nil {
			log.Printf(
				"Skipping line %d: invalid amount %q",
				lineNumber,
				record[3],
			)
			continue
		}

		_, err = stmt.Exec(
			date,
			merchant,
			amount,
		)

		if err != nil {
			http.Error(
				w,
				"Failed to save expense",
				http.StatusInternalServerError,
			)

			log.Printf("insert expense: %v", err)
			return
		}

		imported++
	}

	// -------------------------------------------------
	// Commit
	// -------------------------------------------------

	if err := tx.Commit(); err != nil {
		http.Error(
			w,
			"Failed to commit import",
			http.StatusInternalServerError,
		)
		return
	}

	log.Printf("Imported %d expenses", imported)

	// Return updated list.
	listExpenses(w, r)
}

func GroupExpenses(expenses []Expense) []ExpenseGroup {
	groups := make(map[string]*ExpenseGroup)
	order := []string{}

	for _, expense := range expenses {
		category := expense.Category

		if category == "" {
			category = "Uncategorized"
		}

		group, exists := groups[category]

		if !exists {
			group = &ExpenseGroup{
				Category: category,
			}

			groups[category] = group
			order = append(order, category)
		}

		group.Expenses = append(group.Expenses, expense)
		group.Total += expense.Amount
	}

	result := make([]ExpenseGroup, 0, len(order))

	// Always put Uncategorized first.
	if group, exists := groups["Uncategorized"]; exists {
		result = append(result, *group)
	}

	// Add every other category in its existing order.
	for _, category := range order {
		if category == "Uncategorized" {
			continue
		}

		result = append(result, *groups[category])
	}

	return result
}

func EditField(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	field := r.URL.Query().Get("field")

	if id == "" || field == "" {
		http.Error(w, "Missing parameters", http.StatusBadRequest)
		return
	}

	switch field {
	case "merchant", "category":
	default:
		http.Error(w, "Invalid field", http.StatusBadRequest)
		return
	}

	var (
		value      string
		categories []string
	)

	switch field {

	case "category":
		err := db.QueryRow(`
			SELECT COALESCE(category, '')
			FROM expenses
			WHERE id = ?
		`, id).Scan(&value)

		if err != nil {
			http.Error(w, "Expense not found", http.StatusNotFound)
			return
		}

		value = strings.TrimSpace(value)

		categories, err = loadCategories()
		if err != nil {
			http.Error(w, "Failed to load categories", http.StatusInternalServerError)
			return
		}

	case "merchant":
		var original string

		err := db.QueryRow(`
			SELECT merchant
			FROM expenses
			WHERE id = ?
		`, id).Scan(&original)

		if err != nil {
			http.Error(w, "Expense not found", http.StatusNotFound)
			return
		}

		err = db.QueryRow(`
			SELECT COALESCE(alias, '')
			FROM merchant_aliases
			WHERE original = ?
		`, original).Scan(&value)

		if err == sql.ErrNoRows {
			value = original
		} else if err != nil {
			http.Error(w, "Failed to load merchant", http.StatusInternalServerError)
			return
		}
	}

	data := struct {
		ID         string
		Field      string
		Value      string
		Categories []string
	}{
		ID:         id,
		Field:      field,
		Value:      value,
		Categories: categories,
	}

	if err := inlineEditTemplate.Execute(w, data); err != nil {
		log.Printf("render inline editor: %v", err)
	}
}

func SaveField(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	field := r.URL.Query().Get("field")

	if id == "" || field == "" {
		http.Error(w, "Missing parameters", http.StatusBadRequest)
		return
	}

	value := strings.TrimSpace(r.FormValue("value"))

	switch field {

	case "category":
		newCategory := strings.TrimSpace(r.FormValue("new_value"))

		if value == "__new__" {
			if newCategory == "" {
				http.Error(w, "New category is required", http.StatusBadRequest)
				return
			}

			value = newCategory
		}

		_, err := db.Exec(`
			UPDATE expenses
			SET category = ?
			WHERE id = ?
		`, value, id)

		if err != nil {
			http.Error(
				w,
				"Failed to save category",
				http.StatusInternalServerError,
			)
			return
		}

	case "merchant":

		var original string

		err := db.QueryRow(`
			SELECT merchant
			FROM expenses
			WHERE id = ?
		`, id).Scan(&original)

		if err != nil {
			http.Error(
				w,
				"Expense not found",
				http.StatusNotFound,
			)
			return
		}

		if value == "" || value == original {

			_, err = db.Exec(`
				DELETE FROM merchant_aliases
				WHERE original = ?
			`, original)

		} else {

			_, err = db.Exec(`
				INSERT INTO merchant_aliases (original, alias)
				VALUES (?, ?)
				ON CONFLICT(original)
				DO UPDATE SET alias = excluded.alias
			`, original, value)

		}

		if err != nil {
			http.Error(
				w,
				"Failed to save merchant alias",
				http.StatusInternalServerError,
			)
			return
		}

	default:

		http.Error(
			w,
			"Invalid field",
			http.StatusBadRequest,
		)
		return
	}

	listExpenses(w, r)
}

func loadCategories() ([]string, error) {
	rows, err := db.Query(`
		SELECT DISTINCT TRIM(category)
		FROM expenses
		WHERE category IS NOT NULL
			AND TRIM(category) != ''
		ORDER BY LOWER(TRIM(category)), TRIM(category)
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	categories := []string{}

	for rows.Next() {
		var category string

		if err := rows.Scan(&category); err != nil {
			return nil, err
		}

		categories = append(categories, category)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return categories, nil
}

func EditCategoryGroup(w http.ResponseWriter, r *http.Request) {
	category := r.URL.Query().Get("category")

	data := struct {
		Category string
	}{
		Category: category,
	}

	if err := categoryGroupEditTemplate.Execute(w, data); err != nil {
		log.Printf("render category group editor: %v", err)
	}
}

func SaveCategoryGroup(w http.ResponseWriter, r *http.Request) {
	oldCategory := strings.TrimSpace(r.FormValue("old_category"))
	newCategory := strings.TrimSpace(r.FormValue("category"))

	if oldCategory == "" || newCategory == "" {
		http.Error(w, "Category cannot be empty", http.StatusBadRequest)
		return
	}

	// "Uncategorized" represents NULL/empty categories in the UI.
	if oldCategory == "Uncategorized" {
		_, err := db.Exec(`
			UPDATE expenses
			SET category = ?
			WHERE category IS NULL OR category = ''
		`, newCategory)

		if err != nil {
			http.Error(w, "Failed to rename category", http.StatusInternalServerError)
			log.Printf("rename category: %v", err)
			return
		}
	} else {
		_, err := db.Exec(`
			UPDATE expenses
			SET category = ?
			WHERE category = ?
		`, newCategory, oldCategory)

		if err != nil {
			http.Error(w, "Failed to rename category", http.StatusInternalServerError)
			log.Printf("rename category: %v", err)
			return
		}
	}

	listExpenses(w, r)
}

func DeleteExpense(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")

	if id == "" {
		http.Error(w, "Missing expense ID", http.StatusBadRequest)
		return
	}

	_, err := db.Exec(`
		DELETE FROM expenses
		WHERE id = ?
	`, id)

	if err != nil {
		log.Printf("delete expense: %v", err)
		http.Error(w, "Failed to delete expense", http.StatusInternalServerError)
		return
	}

	listExpenses(w, r)
}
