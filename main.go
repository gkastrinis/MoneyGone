package main

import (
	"log"
	"net/http"
)

func main() {
	if err := InitDB(); err != nil {
		log.Fatal(err)
	}

	http.HandleFunc("/", Home)
	http.HandleFunc("/expenses", Expenses)
	http.HandleFunc("/import", ImportCSV)

	http.HandleFunc("/edit", EditField)
	http.HandleFunc("/save", SaveField)

	http.HandleFunc("/category-group/edit", EditCategoryGroup)
	http.HandleFunc("/category-group/save", SaveCategoryGroup)
	http.HandleFunc("/category", CreateCategory)
	http.HandleFunc("/category/remove", RemoveCategory)

	http.HandleFunc("/expense/delete", DeleteExpense)

	http.Handle(
		"/static/",
		http.StripPrefix(
			"/static/",
			http.FileServer(http.Dir("static")),
		),
	)

	log.Println("Listening on :8080")

	log.Fatal(http.ListenAndServe(":8080", nil))
}
