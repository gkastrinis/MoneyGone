package main

import (
	"bufio"
	"database/sql"
	"encoding/csv"
	"html/template"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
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
		normalized := normalizedSpecialCategory(category)
		key := normalizeCategory(normalized)
		if key == "" || key == normalizeCategory(uncategorizedCategory) {
			return "? TBD"
		}
		if isSpecialCategory(key) {
			return specialCategoryDisplayLabel(key)
		}
		return strings.TrimSpace(normalized)
	},
	"categoryValueLabel": func(category string) string {
		normalized := normalizedSpecialCategory(category)
		key := normalizeCategory(normalized)
		if key == "" || key == normalizeCategory(uncategorizedCategory) {
			return "? TBD"
		}
		if isSpecialCategory(key) {
			return specialCategoryDisplayLabel(key)
		}
		return normalized
	},
	"canRenameCategory": func(category string) bool {
		return true
	},
}

const (
	specialCategoryBudget             = "budget"
	legacySpecialCategoryExpected     = "expected"
	uncategorizedCategory             = "Uncategorized"
	settingCategoryLabelBudget        = "category_label_budget"
	specialCategoryBudgetDefaultLabel = "⬇ budget"
	categoryGarbageCollectionTTL      = 24 * time.Hour
)

var pieChartPalette = []string{
	"#4E79A7",
	"#F28E2B",
	"#E15759",
	"#76B7B2",
	"#59A14F",
	"#EDC948",
	"#B07AA1",
	"#FF9DA7",
	"#9C755F",
	"#BAB0AC",
}

var (
	specialCategoryLabelsMu sync.RWMutex
	specialCategoryLabels   = map[string]string{
		specialCategoryBudget: specialCategoryBudgetDefaultLabel,
	}
)

type categoryPickerData struct {
	Categories []string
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
	month := selectedMonthFromRequest(r)

	if month == "" {
		month = time.Now().Format("2006-01")
	}

	log.Printf("Loading expenses for %s", month)

	rows, err := db.Query(`
		SELECT
			e.id,
			e.date,
			e.merchant,
			COALESCE(
				NULLIF(TRIM(e.merchant_alias_override), ''),
				NULLIF(TRIM(ma.alias), ''),
				e.merchant
			),
			e.amount,
			COALESCE(e.category, ''),
			CASE
				WHEN NULLIF(TRIM(e.merchant_alias_override), '') IS NOT NULL
				THEN 1
				ELSE 0
			END,
			CASE
				WHEN NULLIF(TRIM(ma.alias), '') IS NOT NULL
				THEN 1
				ELSE 0
			END
		FROM expenses e
		LEFT JOIN merchant_aliases ma
			ON ma.original = e.merchant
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
		var hasInstanceAlias int
		var hasGlobalAlias int

		if err := rows.Scan(
			&expense.ID,
			&expense.Date,
			&expense.Merchant,
			&expense.Alias,
			&expense.Amount,
			&expense.Category,
			&hasInstanceAlias,
			&hasGlobalAlias,
		); err != nil {
			log.Printf("scan expense: %v", err)
			continue
		}
		expense.IsInstanceAlias = hasInstanceAlias == 1
		expense.IsGlobalAlias = hasGlobalAlias == 1
		expense.HasDualAlias = expense.IsInstanceAlias && expense.IsGlobalAlias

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
	daysRemaining := 0
	if latestEntryDate != "" {
		latest, parseErr := time.Parse("02/01/2006", latestEntryDate)
		if parseErr == nil {
			monthEnd := t.AddDate(0, 1, 0).AddDate(0, 0, -1)
			daysRemaining = int(monthEnd.Sub(latest).Hours() / 24)
		}
	}
	netTotal := positiveTotal + negativeTotal
	monthToneClass := "month-net-neutral"
	if netTotal > 0 {
		monthToneClass = "month-net-positive"
	} else if netTotal < 0 {
		monthToneClass = "month-net-negative"
	}

	allCategories, err := loadCategories()
	if err != nil {
		http.Error(w, "Failed to load categories", http.StatusInternalServerError)
		log.Printf("load categories for removal: %v", err)
		return
	}
	removableCategories := make([]string, 0, len(allCategories))
	for _, category := range allCategories {
		key := normalizeCategory(category)
		if key == normalizeCategory(specialCategoryBudget) || key == normalizeCategory(uncategorizedCategory) {
			continue
		}
		removableCategories = append(removableCategories, category)
	}

	data := ExpensesPageData{
		CurrentMonth:             t.Format("January 2006"),
		MonthToneClass:           monthToneClass,
		SelectedMonth:            month,
		HasEntries:               len(expenses) > 0,
		PreviousMonth:            previousMonth,
		HasPreviousMonth:         previousMonth != "",
		NextMonth:                nextMonth,
		HasNextMonth:             nextMonth != "",
		LatestEntryDate:          latestEntryDate,
		LatestEntryDaysRemaining: daysRemaining,
		PositiveTotal:            positiveTotal,
		NegativeTotal:            negativeTotal,
		Groups:                   groups,
		RemovableCategories:      removableCategories,
		CategoryBarChart:         buildCategoryBarChart(groups),
	}

	if err := expensesTemplate.Execute(w, data); err != nil {
		log.Printf("render expenses: %v", err)
	}
}

func buildCategoryBarChart(groups []ExpenseGroup) *CategoryBarChartData {
	if len(groups) == 0 {
		return nil
	}

	type categoryBarInput struct {
		category string
		weight   float64
	}

	inputs := make([]categoryBarInput, 0, len(groups))
	var maxWeight float64

	for _, group := range groups {
		if group.Total >= 0 {
			continue
		}

		weight := math.Abs(group.Total)
		if weight == 0 {
			continue
		}

		inputs = append(inputs, categoryBarInput{
			category: group.Category,
			weight:   weight,
		})
		if weight > maxWeight {
			maxWeight = weight
		}
	}

	if len(inputs) == 0 || maxWeight == 0 {
		return nil
	}

	sort.Slice(inputs, func(i, j int) bool {
		return inputs[i].weight > inputs[j].weight
	})

	bars := make([]CategoryBar, 0, len(inputs))
	for i, input := range inputs {
		color := pieChartPalette[i%len(pieChartPalette)]
		bars = append(bars, CategoryBar{
			Category: input.category,
			Color:    color,
			// Reserve room for the amount label after the bar.
			Width: (input.weight / maxWeight) * 58,
			Total: -input.weight,
		})
	}

	return &CategoryBarChartData{Bars: bars}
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
	dateInput := strings.TrimSpace(r.FormValue("date"))
	merchant := normalizeMerchantValue(r.FormValue("merchant"))
	amountString := r.FormValue("amount")

	if dateInput == "" {
		http.Error(w, "Date is required", http.StatusBadRequest)
		return
	}

	parsedDate, err := time.Parse("02/01/2006", dateInput)
	if err != nil {
		http.Error(w, "Invalid date. Use DD/MM/YYYY", http.StatusBadRequest)
		return
	}
	date := parsedDate.Format("02/01/2006")

	if merchant == "" {
		http.Error(w, "Merchant is required", http.StatusBadRequest)
		return
	}

	amount, err := strconv.ParseFloat(amountString, 64)
	if err != nil {
		http.Error(w, "Invalid amount", http.StatusBadRequest)
		return
	}

	if amount == 0 {
		http.Error(w, "Amount cannot be zero", http.StatusBadRequest)
		return
	}

	_, err = db.Exec(`
		INSERT INTO expenses (date, merchant, amount)
		VALUES (?, ?, ?)
	`, date, merchant, amount)

	if err != nil {
		http.Error(w, "Failed to save expense", http.StatusInternalServerError)
		log.Printf("insert expense: %v", err)
		return
	}

	if err := syncAndGarbageCollectCategories(); err != nil {
		http.Error(w, "Failed to update categories", http.StatusInternalServerError)
		log.Printf("sync categories after add expense: %v", err)
		return
	}

	// Return the updated list.
	listExpenses(w, r)
}

func selectedMonthFromRequest(r *http.Request) string {
	month := strings.TrimSpace(r.URL.Query().Get("month"))
	if month != "" {
		return month
	}

	return strings.TrimSpace(r.FormValue("month"))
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

	if err := syncAndGarbageCollectCategories(); err != nil {
		http.Error(w, "Failed to update categories", http.StatusInternalServerError)
		log.Printf("sync categories after import: %v", err)
		return
	}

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

	result := make([]ExpenseGroup, 0, len(order)+3)

	// Always put Uncategorized first.
	if group, exists := groups[uncategorizedCategory]; exists {
		result = append(result, *group)
	}

	if group, exists := groups[specialCategoryBudget]; exists {
		result = append(result, *group)
	}

	// Put starred categories right below budget.
	for _, category := range order {
		if category == uncategorizedCategory ||
			category == specialCategoryBudget ||
			!isStarredCategory(category) {
			continue
		}

		result = append(result, *groups[category])
	}

	// Add every remaining category in its existing order.
	for _, category := range order {
		if category == uncategorizedCategory ||
			category == specialCategoryBudget ||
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
	default:
		return trimmed
	}
}

func isSpecialCategory(category string) bool {
	switch normalizeCategory(category) {
	case specialCategoryBudget:
		return true
	default:
		return false
	}
}

func defaultSpecialCategoryLabel(category string) string {
	switch normalizeCategory(category) {
	case specialCategoryBudget:
		return specialCategoryBudgetDefaultLabel
	default:
		return ""
	}
}

func specialCategorySettingKey(category string) (string, bool) {
	switch normalizeCategory(category) {
	case specialCategoryBudget:
		return settingCategoryLabelBudget, true
	default:
		return "", false
	}
}

func setSpecialCategoryDisplayLabel(category string, label string) {
	normalized := normalizeCategory(category)
	fallback := defaultSpecialCategoryLabel(normalized)
	trimmed := strings.TrimSpace(label)
	if trimmed == "" {
		trimmed = fallback
	}

	specialCategoryLabelsMu.Lock()
	specialCategoryLabels[normalized] = trimmed
	specialCategoryLabelsMu.Unlock()
}

func specialCategoryDisplayLabel(category string) string {
	normalized := normalizeCategory(category)
	fallback := defaultSpecialCategoryLabel(normalized)
	if fallback == "" {
		return strings.TrimSpace(category)
	}

	specialCategoryLabelsMu.RLock()
	label := strings.TrimSpace(specialCategoryLabels[normalized])
	specialCategoryLabelsMu.RUnlock()

	if label == "" {
		return fallback
	}

	return label
}

func syncAndGarbageCollectCategories() error {
	now := time.Now().UTC()
	nowString := now.Format(time.RFC3339)
	cutoff := now.Add(-categoryGarbageCollectionTTL).Format(time.RFC3339)

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, category := range []string{specialCategoryBudget} {
		_, err := tx.Exec(`
			INSERT INTO categories (name, is_system, empty_since, created_at, updated_at)
			VALUES (?, 1, NULL, ?, ?)
			ON CONFLICT(name) DO UPDATE SET
				is_system = 1,
				empty_since = NULL,
				updated_at = excluded.updated_at
		`, category, nowString, nowString)
		if err != nil {
			return err
		}
	}

	rows, err := tx.Query(`
		SELECT
			TRIM(category),
			MIN(SUBSTR(date, 7, 4) || '-' || SUBSTR(date, 4, 2))
		FROM expenses
		WHERE category IS NOT NULL
			AND TRIM(category) != ''
			AND LENGTH(TRIM(date)) = 10
			AND SUBSTR(date, 3, 1) = '/'
			AND SUBSTR(date, 6, 1) = '/'
		GROUP BY LOWER(TRIM(category))
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	referenced := make(map[string]string)
	for rows.Next() {
		var category string
		var firstUsedMonth sql.NullString
		if err := rows.Scan(&category, &firstUsedMonth); err != nil {
			return err
		}

		normalized := normalizedSpecialCategory(category)
		key := normalizeCategory(normalized)
		if key == "" || key == normalizeCategory(uncategorizedCategory) {
			continue
		}

		if isStarredCategory(normalized) || isSpecialCategory(normalized) {
			referenced[key] = ""
		} else if firstUsedMonth.Valid {
			referenced[key] = firstUsedMonth.String
		} else {
			referenced[key] = ""
		}
	}

	if err := rows.Err(); err != nil {
		return err
	}

	for category, createdMonth := range referenced {
		isSystem := 0
		if isSpecialCategory(category) {
			isSystem = 1
		}
		var existingName string
		var existingMonth sql.NullString
		existingUserCreated := 0
		err := tx.QueryRow(`
			SELECT name, created_month, is_user_created
			FROM categories
			WHERE LOWER(TRIM(name)) = LOWER(?)
			ORDER BY is_user_created DESC
			LIMIT 1
		`, category).Scan(&existingName, &existingMonth, &existingUserCreated)
		if err == sql.ErrNoRows {
			_, err = tx.Exec(`
				INSERT INTO categories (name, is_system, created_month, empty_since, created_at, updated_at)
				VALUES (?, ?, NULLIF(?, ''), NULL, ?, ?)
			`, category, isSystem, createdMonth, nowString, nowString)
		} else if err == nil {
			if existingMonth.Valid {
				createdMonth = existingMonth.String
			}
			if isStarredCategory(category) || isSpecialCategory(category) {
				createdMonth = ""
			}
			_, err = tx.Exec(`
				UPDATE categories
				SET is_system = CASE WHEN is_system = 1 OR ? = 1 THEN 1 ELSE 0 END,
					is_user_created = MAX(is_user_created, ?),
					created_month = NULLIF(?, ''),
					empty_since = NULL,
					updated_at = ?
				WHERE LOWER(TRIM(name)) = LOWER(?)
			`, isSystem, existingUserCreated, createdMonth, nowString, category)
		}
		if err != nil {
			return err
		}
	}

	if len(referenced) == 0 {
		_, err = tx.Exec(`
			UPDATE categories
			SET
				empty_since = COALESCE(empty_since, ?),
				updated_at = ?
			WHERE is_system = 0
				AND is_user_created = 0
		`, nowString, nowString)
		if err != nil {
			return err
		}
	} else {
		placeholders := strings.Repeat(",?", len(referenced)-1)
		query := `
			UPDATE categories
			SET
				empty_since = COALESCE(empty_since, ?),
				updated_at = ?
			WHERE is_system = 0
				AND is_user_created = 0
				AND LOWER(TRIM(name)) NOT IN (?` + placeholders + `)
		`

		args := make([]any, 0, 2+len(referenced))
		args = append(args, nowString, nowString)
		for category := range referenced {
			args = append(args, category)
		}

		_, err = tx.Exec(query, args...)
		if err != nil {
			return err
		}
	}

	_, err = tx.Exec(`
		DELETE FROM categories
		WHERE is_system = 0
			AND is_user_created = 0
			AND empty_since IS NOT NULL
			AND empty_since <= ?
	`, cutoff)
	if err != nil {
		return err
	}

	return tx.Commit()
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
		value          string
		categoryPicker *categoryPickerData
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

		categoryPicker, err = loadCategoryPicker(month, value)
		if err != nil {
			http.Error(w, "Failed to load category picker", http.StatusInternalServerError)
			return
		}

	case "merchant":
		var (
			merchant      string
			override      string
			merchantAlias string
		)

		err := db.QueryRow(`
			SELECT
				e.merchant,
				COALESCE(e.merchant_alias_override, ''),
				COALESCE(ma.alias, '')
			FROM expenses e
			LEFT JOIN merchant_aliases ma
				ON ma.original = e.merchant
			WHERE e.id = ?
		`, id).Scan(&merchant, &override, &merchantAlias)

		if err != nil {
			http.Error(w, "Expense not found", http.StatusNotFound)
			return
		}

		override = strings.TrimSpace(override)
		merchantAlias = strings.TrimSpace(merchantAlias)

		if override != "" {
			value = normalizeMerchantValue(override)
		} else if merchantAlias != "" {
			value = normalizeMerchantValue(merchantAlias)
		} else {
			value = normalizeMerchantValue(merchant)
		}
	}

	data := struct {
		ID             string
		Field          string
		Value          string
		CategoryPicker *categoryPickerData
		Month          string
	}{
		ID:             id,
		Field:          field,
		Value:          value,
		CategoryPicker: categoryPicker,
		Month:          month,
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

		if err := syncAndGarbageCollectCategories(); err != nil {
			http.Error(w, "Failed to update categories", http.StatusInternalServerError)
			log.Printf("sync categories after save field: %v", err)
			return
		}

	case "merchant":
		scope := strings.TrimSpace(r.FormValue("alias_scope"))
		if scope == "" {
			scope = "this"
		}

		value = normalizeMerchantValue(value)
		var original string
		var merchantAlias string

		err := db.QueryRow(`
			SELECT e.merchant, COALESCE(ma.alias, '')
			FROM expenses e
			LEFT JOIN merchant_aliases ma
				ON ma.original = e.merchant
			WHERE e.id = ?
		`, id).Scan(&original, &merchantAlias)

		if err != nil {
			http.Error(
				w,
				"Expense not found",
				http.StatusNotFound,
			)
			return
		}

		original = normalizeMerchantValue(original)
		merchantAlias = normalizeMerchantValue(merchantAlias)

		switch scope {
		case "this":
			baseline := original
			if merchantAlias != "" {
				baseline = merchantAlias
			}

			if value == "" || value == baseline {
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

		case "all":
			if value == "" || value == original {
				_, err = db.Exec(`
					DELETE FROM merchant_aliases
					WHERE original = ?
				`, original)
			} else {
				_, err = db.Exec(`
					INSERT INTO merchant_aliases (original, alias)
					VALUES (?, ?)
					ON CONFLICT(original) DO UPDATE SET alias = excluded.alias
				`, original, value)
			}

		default:
			http.Error(
				w,
				"Invalid alias scope",
				http.StatusBadRequest,
			)
			return
		}

		if err != nil {
			http.Error(
				w,
				"Failed to save merchant alias",
				http.StatusInternalServerError,
			)
			return
		}

		if scope == "all" && value == merchantAlias {
			_, err = db.Exec(`
				UPDATE expenses
				SET merchant_alias_override = NULL
				WHERE merchant = ?
					AND merchant_alias_override = ?
			`, original, value)
			if err != nil {
				http.Error(
					w,
					"Failed to normalize merchant aliases",
					http.StatusInternalServerError,
				)
				return
			}
		}

	default:

		http.Error(
			w,
			"Invalid field",
			http.StatusBadRequest,
		)
		return
	}

	if err := syncAndGarbageCollectCategories(); err != nil {
		http.Error(w, "Failed to update categories", http.StatusInternalServerError)
		log.Printf("sync categories after group rename: %v", err)
		return
	}

	listExpenses(w, r)
}

func CreateCategory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	category := normalizedSpecialCategory(strings.TrimSpace(r.FormValue("category")))
	if category == "" {
		http.Error(w, "Category name is required", http.StatusBadRequest)
		return
	}
	if normalizeCategory(category) == normalizeCategory(uncategorizedCategory) {
		http.Error(w, "TBD is a reserved category", http.StatusBadRequest)
		return
	}

	tx, err := db.Begin()
	if err != nil {
		http.Error(w, "Failed to create category", http.StatusInternalServerError)
		log.Printf("begin create category: %v", err)
		return
	}
	defer tx.Rollback()

	var existing string
	err = tx.QueryRow(`
		SELECT name
		FROM categories
		WHERE LOWER(TRIM(name)) = LOWER(?)
		ORDER BY is_user_created DESC
		LIMIT 1
	`, category).Scan(&existing)
	if err == sql.ErrNoRows {
		err = tx.QueryRow(`
			SELECT TRIM(category)
			FROM expenses
			WHERE category IS NOT NULL
				AND LOWER(TRIM(category)) = LOWER(?)
			ORDER BY category
			LIMIT 1
		`, category).Scan(&existing)
	}
	if err != nil && err != sql.ErrNoRows {
		http.Error(w, "Failed to check category", http.StatusInternalServerError)
		log.Printf("find existing category: %v", err)
		return
	}
	if err == nil {
		category = normalizedSpecialCategory(existing)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	isSystem := 0
	if isSpecialCategory(category) {
		isSystem = 1
	}
	createdMonth := categoryCreatedMonth(category, selectedMonthFromRequest(r))
	_, err = tx.Exec(`
		INSERT INTO categories (name, is_system, is_user_created, created_month, empty_since, created_at, updated_at)
		VALUES (?, ?, 1, NULLIF(?, ''), NULL, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			is_user_created = 1,
			created_month = CASE
				WHEN excluded.created_month IS NULL THEN NULL
				ELSE COALESCE(categories.created_month, excluded.created_month)
			END,
			empty_since = NULL,
			updated_at = excluded.updated_at
	`, category, isSystem, createdMonth, now, now)
	if err != nil {
		http.Error(w, "Failed to create category", http.StatusInternalServerError)
		log.Printf("insert category: %v", err)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "Failed to create category", http.StatusInternalServerError)
		log.Printf("commit category: %v", err)
		return
	}

	listExpenses(w, r)
}

func RemoveCategory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	requestedCategory := strings.TrimSpace(r.FormValue("category"))
	if requestedCategory == "" {
		http.Error(w, "Category is required", http.StatusBadRequest)
		return
	}
	key := normalizeCategory(requestedCategory)
	if key == normalizeCategory(specialCategoryBudget) || key == normalizeCategory(uncategorizedCategory) {
		http.Error(w, "This category cannot be removed", http.StatusBadRequest)
		return
	}

	tx, err := db.Begin()
	if err != nil {
		http.Error(w, "Failed to remove category", http.StatusInternalServerError)
		log.Printf("begin remove category: %v", err)
		return
	}
	defer tx.Rollback()

	var category string
	err = tx.QueryRow(`
		SELECT name
		FROM categories
		WHERE LOWER(TRIM(name)) = LOWER(?)
			AND is_system = 0
		LIMIT 1
	`, requestedCategory).Scan(&category)
	if err == sql.ErrNoRows {
		http.Error(w, "Category not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Failed to find category", http.StatusInternalServerError)
		log.Printf("find category to remove: %v", err)
		return
	}

	_, err = tx.Exec(`
		UPDATE expenses
		SET category = NULL
		WHERE LOWER(TRIM(category)) = LOWER(?)
	`, category)
	if err != nil {
		http.Error(w, "Failed to clear category from expenses", http.StatusInternalServerError)
		log.Printf("clear removed category: %v", err)
		return
	}
	_, err = tx.Exec(`
		DELETE FROM categories
		WHERE LOWER(TRIM(name)) = LOWER(?)
			AND is_system = 0
	`, category)
	if err != nil {
		http.Error(w, "Failed to remove category", http.StatusInternalServerError)
		log.Printf("delete category: %v", err)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "Failed to remove category", http.StatusInternalServerError)
		log.Printf("commit category removal: %v", err)
		return
	}

	if err := syncAndGarbageCollectCategories(); err != nil {
		http.Error(w, "Failed to update categories", http.StatusInternalServerError)
		log.Printf("sync categories after remove: %v", err)
		return
	}
	listExpenses(w, r)
}

func loadCategories() ([]string, error) {
	rows, err := db.Query(`
		SELECT c.name
		FROM categories c
		WHERE c.is_user_created = 1 OR EXISTS (
				SELECT 1
				FROM expenses e
				WHERE e.category IS NOT NULL
					AND TRIM(e.category) != ''
					AND LOWER(TRIM(e.category)) = LOWER(TRIM(c.name))
			)
		ORDER BY LOWER(c.name), c.name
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

		normalizedCategory := normalizedSpecialCategory(category)
		normalized := normalizeCategory(normalizedCategory)
		if _, exists := seen[normalized]; exists {
			continue
		}
		seen[normalized] = struct{}{}

		categories = append(categories, normalizedCategory)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return prioritizeStarredCategories(categories), nil
}

func categoryCreatedMonth(category, requestedMonth string) string {
	if isStarredCategory(category) || isSpecialCategory(category) ||
		normalizeCategory(category) == normalizeCategory(uncategorizedCategory) {
		return ""
	}

	month := strings.TrimSpace(requestedMonth)
	if _, err := time.Parse("2006-01", month); err == nil {
		return month
	}
	return time.Now().Format("2006-01")
}

func loadCategoryPicker(selectedMonth, selectedCategory string) (*categoryPickerData, error) {
	allCategories, err := loadCategories()
	if err != nil {
		return nil, err
	}

	categories := []string{specialCategoryBudget}
	seen := map[string]struct{}{
		specialCategoryBudget: {},
	}
	for _, category := range allCategories {
		if !isStarredCategory(category) {
			continue
		}
		key := normalizeCategory(category)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		categories = append(categories, category)
	}

	month := strings.TrimSpace(selectedMonth)
	if _, err := time.Parse("2006-01", month); err != nil {
		month = time.Now().Format("2006-01")
	}
	monthRows, err := db.Query(`
		SELECT c.name
		FROM categories c
		WHERE c.created_month = ?
			AND LOWER(TRIM(c.name)) != LOWER(?)
			AND LOWER(TRIM(c.name)) != LOWER(?)
			AND SUBSTR(LTRIM(c.name), 1, 1) != '*'
			AND (
				c.is_user_created = 1
				OR EXISTS (
					SELECT 1
					FROM expenses e
					WHERE e.category IS NOT NULL
						AND LOWER(TRIM(e.category)) = LOWER(TRIM(c.name))
				)
			)
		ORDER BY LOWER(c.name), c.name
	`, month, specialCategoryBudget, uncategorizedCategory)
	if err != nil {
		return nil, err
	}
	for monthRows.Next() {
		var category string
		if err := monthRows.Scan(&category); err != nil {
			monthRows.Close()
			return nil, err
		}
		category = normalizedSpecialCategory(category)
		key := normalizeCategory(category)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		categories = append(categories, category)
	}
	if err := monthRows.Err(); err != nil {
		monthRows.Close()
		return nil, err
	}
	if err := monthRows.Close(); err != nil {
		return nil, err
	}

	selectedCategory = normalizedSpecialCategory(strings.TrimSpace(selectedCategory))
	if selectedCategory != "" {
		key := normalizeCategory(selectedCategory)
		if _, exists := seen[key]; !exists {
			categories = append(categories, selectedCategory)
		}
	}

	return &categoryPickerData{
		Categories: prioritizeStarredCategories(categories),
	}, nil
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
		if normalizeCategory(category) == specialCategoryBudget ||
			!isStarredCategory(category) {
			continue
		}

		prioritized = append(prioritized, category)
	}

	for _, category := range categories {
		if normalizeCategory(category) == specialCategoryBudget ||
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
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	month := strings.TrimSpace(r.URL.Query().Get("month"))

	if category == "" {
		http.Error(w, "Missing category", http.StatusBadRequest)
		return
	}

	displayCategory := category
	if isSpecialCategory(category) {
		displayCategory = specialCategoryDisplayLabel(category)
	}

	data := struct {
		OldCategory string
		Category    string
		Month       string
	}{
		OldCategory: category,
		Category:    displayCategory,
		Month:       month,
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

	if isSpecialCategory(oldCategory) {
		settingKey, ok := specialCategorySettingKey(oldCategory)
		if !ok {
			http.Error(w, "Invalid special category", http.StatusBadRequest)
			return
		}

		_, err := db.Exec(`
			INSERT INTO app_settings (key, value)
			VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value
		`, settingKey, newCategory)
		if err != nil {
			http.Error(w, "Failed to rename category", http.StatusInternalServerError)
			log.Printf("save special category label: %v", err)
			return
		}

		setSpecialCategoryDisplayLabel(oldCategory, newCategory)
		listExpenses(w, r)
		return
	}

	newCategory = normalizedSpecialCategory(newCategory)

	tx, err := db.Begin()
	if err != nil {
		http.Error(w, "Failed to rename category", http.StatusInternalServerError)
		log.Printf("begin rename category: %v", err)
		return
	}
	defer tx.Rollback()

	oldIsUserCreated := 0
	var oldCreatedMonth sql.NullString
	if normalizeCategory(oldCategory) != normalizeCategory(uncategorizedCategory) {
		err = tx.QueryRow(`
			SELECT is_user_created, created_month
			FROM categories
			WHERE LOWER(TRIM(name)) = LOWER(?)
			ORDER BY is_user_created DESC
			LIMIT 1
		`, oldCategory).Scan(&oldIsUserCreated, &oldCreatedMonth)
		if err != nil && err != sql.ErrNoRows {
			http.Error(w, "Failed to load category", http.StatusInternalServerError)
			log.Printf("load category before rename: %v", err)
			return
		}
	}

	newIsUserCreated := oldIsUserCreated
	var targetCreatedMonth sql.NullString
	if normalizeCategory(oldCategory) != normalizeCategory(newCategory) {
		var targetName string
		var targetIsUserCreated int
		err = tx.QueryRow(`
			SELECT name, is_user_created, created_month
			FROM categories
			WHERE LOWER(TRIM(name)) = LOWER(?)
			ORDER BY is_user_created DESC
			LIMIT 1
		`, newCategory).Scan(&targetName, &targetIsUserCreated, &targetCreatedMonth)
		if err == nil {
			newCategory = normalizedSpecialCategory(targetName)
			if targetIsUserCreated > newIsUserCreated {
				newIsUserCreated = targetIsUserCreated
			}
		} else if err != sql.ErrNoRows {
			http.Error(w, "Failed to check category", http.StatusInternalServerError)
			log.Printf("check renamed category: %v", err)
			return
		}
	}
	if normalizeCategory(oldCategory) == normalizeCategory(uncategorizedCategory) {
		newIsUserCreated = 1
	}

	createdMonth := ""
	switch {
	case isStarredCategory(newCategory) || isSpecialCategory(newCategory):
		createdMonth = ""
	case targetCreatedMonth.Valid:
		createdMonth = targetCreatedMonth.String
	case !isStarredCategory(oldCategory) && oldCreatedMonth.Valid:
		createdMonth = oldCreatedMonth.String
	default:
		createdMonth = categoryCreatedMonth(newCategory, selectedMonthFromRequest(r))
	}

	if normalizeCategory(oldCategory) == normalizeCategory(uncategorizedCategory) {
		_, err = tx.Exec(`
			UPDATE expenses
			SET category = ?
			WHERE category IS NULL OR TRIM(category) = ''
		`, newCategory)
	} else {
		_, err = tx.Exec(`
			UPDATE expenses
			SET category = ?
			WHERE LOWER(TRIM(category)) = LOWER(?)
		`, newCategory, oldCategory)
	}
	if err != nil {
		http.Error(w, "Failed to rename category", http.StatusInternalServerError)
		log.Printf("rename category: %v", err)
		return
	}

	if normalizeCategory(oldCategory) != normalizeCategory(uncategorizedCategory) {
		_, err = tx.Exec(`
			DELETE FROM categories
			WHERE LOWER(TRIM(name)) = LOWER(?)
		`, oldCategory)
		if err != nil {
			http.Error(w, "Failed to rename category", http.StatusInternalServerError)
			log.Printf("remove old category record: %v", err)
			return
		}
	}

	isSystem := 0
	if isSpecialCategory(newCategory) {
		isSystem = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = tx.Exec(`
		INSERT INTO categories (name, is_system, is_user_created, created_month, empty_since, created_at, updated_at)
		VALUES (?, ?, ?, NULLIF(?, ''), NULL, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			is_system = CASE WHEN excluded.is_system = 1 THEN 1 ELSE categories.is_system END,
			is_user_created = MAX(categories.is_user_created, excluded.is_user_created),
			created_month = CASE
				WHEN excluded.created_month IS NULL THEN NULL
				ELSE COALESCE(categories.created_month, excluded.created_month)
			END,
			empty_since = NULL,
			updated_at = excluded.updated_at
	`, newCategory, isSystem, newIsUserCreated, createdMonth, now, now)
	if err != nil {
		http.Error(w, "Failed to save renamed category", http.StatusInternalServerError)
		log.Printf("save renamed category: %v", err)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "Failed to rename category", http.StatusInternalServerError)
		log.Printf("commit category rename: %v", err)
		return
	}
	if err := syncAndGarbageCollectCategories(); err != nil {
		http.Error(w, "Failed to update categories", http.StatusInternalServerError)
		log.Printf("sync categories after rename: %v", err)
		return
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

	if err := syncAndGarbageCollectCategories(); err != nil {
		http.Error(w, "Failed to update categories", http.StatusInternalServerError)
		log.Printf("sync categories after delete expense: %v", err)
		return
	}

	listExpenses(w, r)
}
