package main

type Expense struct {
	ID                  int
	Date                string
	Merchant            string
	Alias               string
	IsGlobalAlias       bool
	IsInstanceAlias     bool
	HasDualAlias        bool
	IsDuplicateMerchant bool
	Amount              float64
	Category            string
}

type ExpenseGroup struct {
	Category string
	Expenses []Expense
	Total    float64
}

type ExpensesPageData struct {
	CurrentMonth             string
	MonthToneClass           string
	SelectedMonth            string
	HasEntries               bool
	PreviousMonth            string
	HasPreviousMonth         bool
	NextMonth                string
	HasNextMonth             bool
	LatestEntryDate          string
	LatestEntryDaysRemaining int
	PositiveTotal            float64
	NegativeTotal            float64
	Groups                   []ExpenseGroup
	RemovableCategories      []string
	CategoryBarChart         *CategoryBarChartData
}

type CategoryBarChartData struct {
	Bars []CategoryBar
}

type CategoryBar struct {
	Category string
	Color    string
	Width    float64
	Total    float64
}

func (e Expense) IsNegative() bool {
	return e.Amount < 0
}

func (e Expense) HasCategory() bool {
	return e.Category != ""
}

func (e Expense) IsSmallNegative() bool {
	return e.Amount < 0 && e.Amount >= -15
}
