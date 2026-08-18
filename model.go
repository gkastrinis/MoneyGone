package main

type Expense struct {
	ID       int
	Date     string
	Merchant string
	Alias    string
	Amount   float64
	Category string
}

type ExpenseGroup struct {
	Category string
	Expenses []Expense
	Total    float64
}

type ExpensesPageData struct {
	CurrentMonth  string
	PreviousMonth string
	NextMonth     string
	Groups        []ExpenseGroup
}

func (e Expense) IsNegative() bool {
	return e.Amount < 0
}

func (e Expense) HasCategory() bool {
	return e.Category != ""
}
