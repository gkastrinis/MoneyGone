package main

import (
	"bufio"
	"encoding/csv"
	"html/template"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

var templateFuncs = template.FuncMap{
	"isNegative": func(amount float64) bool {
		return amount < 0
	},
	"abs": func(amount float64) float64 {
		return math.Abs(amount)
	},
	"categoryLabel": func(category string) string {
		normalized := normalizeCategory(category)
		switch normalized {
		case specialCategoryBudget:
			return "⬇ budget"
		case specialCategoryRecurring:
			return "⬆ recurring"
		default:
			if normalized == "" || normalized == normalizeCategory(uncategorizedCategory) {
				return "TBD"
			}
			return strings.TrimSpace(category)
		}
	},
	"categoryValueLabel": func(category string) string {
		normalized := normalizedSpecialCategory(category)
		if normalizeCategory(normalized) == "" ||
			normalizeCategory(normalized) == normalizeCategory(uncategorizedCategory) {
			return "TBD"
		}
		return normalized
	},
	"canRenameCategory": func(category string) bool {
		return !isSpecialCategory(category)
	},
}

const (
	specialCategoryBudget         = "budget"
	specialCategoryRecurring      = "recurring"
	legacySpecialCategoryExpected = "expected"
	uncategorizedCategory         = "Uncategorized"
)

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
		template.New("inline_edit.html").
			Funcs(templateFuncs).
			ParseFiles("templates/inline_edit.html"),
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
			COALESCE(NULLIF(TRIM(e.merchant_alias_override), ''), e.merchant),
			e.amount,
			COALESCE(e.category, '')
		FROM expenses e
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

	markDuplicateMerchantsInMonth(expenses)
	groups := GroupExpenses(expenses)
	latestEntryDate := latestDateInMonth(expenses)
	positiveTotal, negativeTotal := monthlyTotals(expenses)

	t, err := time.Parse("2006-01", month)
	if err != nil {
		http.Error(w, "Invalid month", http.StatusBadRequest)
		return
	}

	navigableMonths, err := loadNavigableMonths(time.Now().Format("2006-01"))
	if err != nil {
		http.Error(w, "Failed to load month navigation", http.StatusInternalServerError)
		log.Printf("query navigable months: %v", err)
		return
	}

	previousMonth, nextMonth := findAdjacentNavigableMonths(month, navigableMonths)

	data := ExpensesPageData{
		CurrentMonth:     t.Format("January 2006"),
		SelectedMonth:    month,
		HasEntries:       len(expenses) > 0,
		PreviousMonth:    previousMonth,
		HasPreviousMonth: previousMonth != "",
		NextMonth:        nextMonth,
		HasNextMonth:     nextMonth != "",
		LatestEntryDate:  latestEntryDate,
		PositiveTotal:    positiveTotal,
		NegativeTotal:    negativeTotal,
		Groups:           groups,
	}

	if err := expensesTemplate.Execute(w, data); err != nil {
		log.Printf("render expenses: %v", err)
	}
}

func latestDateInMonth(expenses []Expense) string {
	var latest time.Time
	var latestRaw string

	for _, expense := range expenses {
		d, err := time.Parse("02/01/2006", expense.Date)
		if err != nil {
			continue
		}

		if latestRaw == "" || d.After(latest) {
			latest = d
			latestRaw = expense.Date
		}
	}

	return latestRaw
}

func monthlyTotals(expenses []Expense) (float64, float64) {
	var positiveTotal float64
	var negativeTotal float64

	for _, expense := range expenses {
		if expense.Amount >= 0 {
			positiveTotal += expense.Amount
			continue
		}

		negativeTotal += expense.Amount
	}

	return positiveTotal, negativeTotal
}

func markDuplicateMerchantsInMonth(expenses []Expense) {
	counts := make(map[string]int)

	for i := range expenses {
		key := duplicateMerchantKey(expenses[i])
		if key == "" {
			continue
		}
		counts[key]++
	}

	for i := range expenses {
		key := duplicateMerchantKey(expenses[i])
		expenses[i].IsDuplicateMerchant = key != "" && counts[key] > 1
	}
}

func duplicateMerchantKey(expense Expense) string {
	merchant := strings.ToLower(strings.TrimSpace(expense.Merchant))
	if merchant == "" {
		return ""
	}

	date := strings.TrimSpace(expense.Date)
	amount := strconv.FormatFloat(expense.Amount, 'f', 2, 64)

	return merchant + "|" + date + "|" + amount
}

func loadNavigableMonths(currentMonth string) ([]string, error) {
	rows, err := db.Query(`
		SELECT DISTINCT
			substr(date, 7, 4) || '-' || substr(date, 4, 2) AS month
		FROM expenses
		WHERE length(date) >= 10
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	monthsSet := map[string]struct{}{
		currentMonth: {},
	}

	for rows.Next() {
		var month string
		if err := rows.Scan(&month); err != nil {
			return nil, err
		}

		if _, err := time.Parse("2006-01", month); err != nil {
			continue
		}

		monthsSet[month] = struct{}{}
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	months := make([]string, 0, len(monthsSet))
	for month := range monthsSet {
		months = append(months, month)
	}

	sort.Strings(months)
	return months, nil
}

func findAdjacentNavigableMonths(selectedMonth string, months []string) (string, string) {
	var previousMonth string
	var nextMonth string

	for _, month := range months {
		if month < selectedMonth {
			previousMonth = month
			continue
		}

		if month > selectedMonth {
			nextMonth = month
			break
		}
	}

	return previousMonth, nextMonth
}

func addExpense(w http.ResponseWriter, r *http.Request) {
	merchant := normalizeMerchantValue(r.FormValue("merchant"))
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
		merchant := normalizeMerchantValue(record[2])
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
		category := canonicalCategory(expense.Category)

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

	ensureCategoryGroup(groups, &order, uncategorizedCategory)
	ensureCategoryGroup(groups, &order, specialCategoryBudget)
	ensureCategoryGroup(groups, &order, specialCategoryRecurring)

	result := make([]ExpenseGroup, 0, len(order)+3)

	// Always put Uncategorized first.
	if group, exists := groups[uncategorizedCategory]; exists {
		result = append(result, *group)
	}

	if group, exists := groups[specialCategoryBudget]; exists {
		result = append(result, *group)
	}

	if group, exists := groups[specialCategoryRecurring]; exists {
		result = append(result, *group)
	}

	// Put starred categories right below budget/recurring.
	for _, category := range order {
		if category == uncategorizedCategory ||
			category == specialCategoryBudget ||
			category == specialCategoryRecurring ||
			!isStarredCategory(category) {
			continue
		}

		result = append(result, *groups[category])
	}

	// Add every remaining category in its existing order.
	for _, category := range order {
		if category == uncategorizedCategory ||
			category == specialCategoryBudget ||
			category == specialCategoryRecurring ||
			isStarredCategory(category) {
			continue
		}

		result = append(result, *groups[category])
	}

	return result
}

func ensureCategoryGroup(groups map[string]*ExpenseGroup, order *[]string, category string) {
	if _, exists := groups[category]; exists {
		return
	}

	groups[category] = &ExpenseGroup{Category: category}
	*order = append(*order, category)
}

func canonicalCategory(category string) string {
	trimmed := strings.TrimSpace(category)
	if trimmed == "" {
		return uncategorizedCategory
	}

	return normalizedSpecialCategory(trimmed)
}

func normalizeCategory(category string) string {
	return strings.ToLower(strings.TrimSpace(category))
}

func normalizeMerchantValue(merchant string) string {
	return strings.ToUpper(strings.TrimSpace(merchant))
}

func normalizedSpecialCategory(category string) string {
	trimmed := strings.TrimSpace(category)
	switch normalizeCategory(trimmed) {
	case specialCategoryBudget:
		return specialCategoryBudget
	case specialCategoryRecurring, legacySpecialCategoryExpected:
		return specialCategoryRecurring
	default:
		return trimmed
	}
}

func isSpecialCategory(category string) bool {
	switch normalizeCategory(category) {
	case specialCategoryBudget, specialCategoryRecurring:
		return true
	default:
		return false
	}
}

func EditField(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	field := r.URL.Query().Get("field")
	month := strings.TrimSpace(r.URL.Query().Get("month"))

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
		value = normalizedSpecialCategory(value)

		categories, err = loadCategories()
		if err != nil {
			http.Error(w, "Failed to load categories", http.StatusInternalServerError)
			return
		}

	case "merchant":
		var (
			merchant string
			override string
		)

		err := db.QueryRow(`
			SELECT merchant, COALESCE(merchant_alias_override, '')
			FROM expenses
			WHERE id = ?
		`, id).Scan(&merchant, &override)

		if err != nil {
			http.Error(w, "Expense not found", http.StatusNotFound)
			return
		}

		override = strings.TrimSpace(override)
		if override != "" {
			value = normalizeMerchantValue(override)
		} else {
			value = normalizeMerchantValue(merchant)
		}
	}

	data := struct {
		ID         string
		Field      string
		Value      string
		Categories []string
		Month      string
	}{
		ID:         id,
		Field:      field,
		Value:      value,
		Categories: categories,
		Month:      month,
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

			value = normalizedSpecialCategory(newCategory)
		}
		value = normalizedSpecialCategory(value)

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
		value = normalizeMerchantValue(value)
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

		original = normalizeMerchantValue(original)

		if value == "" || value == original {
			_, err = db.Exec(`
				UPDATE expenses
				SET merchant_alias_override = NULL
				WHERE id = ?
			`, id)
		} else {
			_, err = db.Exec(`
				UPDATE expenses
				SET merchant_alias_override = ?
				WHERE id = ?
			`, value, id)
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
	seen := map[string]struct{}{}

	for rows.Next() {
		var category string

		if err := rows.Scan(&category); err != nil {
			return nil, err
		}

		normalized := normalizeCategory(normalizedSpecialCategory(category))
		if _, exists := seen[normalized]; exists {
			continue
		}
		seen[normalized] = struct{}{}

		categories = append(categories, normalizedSpecialCategory(category))
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	if _, exists := seen[specialCategoryBudget]; !exists {
		categories = append([]string{specialCategoryBudget}, categories...)
	}
	if _, exists := seen[specialCategoryRecurring]; !exists {
		insertAt := 0
		if len(categories) > 0 && categories[0] == specialCategoryBudget {
			insertAt = 1
		}
		categories = append(categories[:insertAt], append([]string{specialCategoryRecurring}, categories[insertAt:]...)...)
	}

	return prioritizeStarredCategories(categories), nil
}

func prioritizeStarredCategories(categories []string) []string {
	if len(categories) == 0 {
		return categories
	}

	prioritized := make([]string, 0, len(categories))

	for _, category := range categories {
		if normalizeCategory(category) == specialCategoryBudget {
			prioritized = append(prioritized, category)
		}
	}

	for _, category := range categories {
		if normalizeCategory(category) == specialCategoryRecurring {
			prioritized = append(prioritized, category)
		}
	}

	for _, category := range categories {
		if normalizeCategory(category) == specialCategoryBudget ||
			normalizeCategory(category) == specialCategoryRecurring ||
			!isStarredCategory(category) {
			continue
		}

		prioritized = append(prioritized, category)
	}

	for _, category := range categories {
		if normalizeCategory(category) == specialCategoryBudget ||
			normalizeCategory(category) == specialCategoryRecurring ||
			isStarredCategory(category) {
			continue
		}

		prioritized = append(prioritized, category)
	}

	return prioritized
}

func isStarredCategory(category string) bool {
	return strings.HasPrefix(strings.TrimSpace(category), "*")
}

func EditCategoryGroup(w http.ResponseWriter, r *http.Request) {
	category := r.URL.Query().Get("category")
	month := strings.TrimSpace(r.URL.Query().Get("month"))
	if isSpecialCategory(category) {
		http.Error(w, "Category is not renamable", http.StatusForbidden)
		return
	}

	data := struct {
		Category string
		Month    string
	}{
		Category: category,
		Month:    month,
	}

	if err := categoryGroupEditTemplate.Execute(w, data); err != nil {
		log.Printf("render category group editor: %v", err)
	}
}

func SaveCategoryGroup(w http.ResponseWriter, r *http.Request) {
	oldCategory := strings.TrimSpace(r.FormValue("old_category"))
	newCategory := strings.TrimSpace(r.FormValue("category"))
	newCategory = normalizedSpecialCategory(newCategory)

	if oldCategory == "" || newCategory == "" {
		http.Error(w, "Category cannot be empty", http.StatusBadRequest)
		return
	}

	if isSpecialCategory(oldCategory) {
		http.Error(w, "Category is not renamable", http.StatusForbidden)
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
