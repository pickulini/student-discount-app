package postgres

import (
	"context"
	"os"
	"sync"
	"testing"
)

func TestTicketRedemptionPostgres(t *testing.T) {
	dsn := os.Getenv("TICKET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh test database with project migrations")
	}
	ctx := context.Background()
	db, err := NewDB(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Pool.Close()

	var buyer, company, otherCompany, offer, order int64
	var token string
	insert := func(query string, dest any, args ...any) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, query, args...).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	insert("INSERT INTO users (email, password_hash, full_name, referral_code) VALUES ('ticket-regression@example.test', 'test', 'Buyer', 'TICKETREG') RETURNING id", &buyer)
	insert("INSERT INTO companies (name) VALUES ('Ticket test') RETURNING id", &company)
	insert("INSERT INTO companies (name) VALUES ('Other company') RETURNING id", &otherCompany)
	insert("INSERT INTO offers (company_id, title, discount_type, discount_value, start_at, end_at) VALUES ($1, 'Event', 'fixed', 0, now(), now()) RETURNING id", &offer, company)
	if err := db.Pool.QueryRow(ctx, "INSERT INTO orders (user_id, company_id, offer_id, subtotal, total_amount, status) VALUES ($1, $2, $3, 1000, 1000, 'paid') RETURNING id, ticket_token::text", buyer, company, offer).Scan(&order, &token); err != nil {
		t.Fatal(err)
	}

	repo := NewCabinetRepo(db)
	companies := []int64{company}
	ticket, err := repo.FindByCode(ctx, token, companies, &offer)
	if err != nil || ticket == nil || ticket.ID != order {
		t.Fatalf("expected the matching ticket, got %#v, %v", ticket, err)
	}
	for _, scope := range []struct {
		companies []int64
		offer     int64
	}{
		{[]int64{otherCompany}, offer},
		{companies, offer + 1},
	} {
		ticket, err := repo.FindByCode(ctx, token, scope.companies, &scope.offer)
		if err != nil || ticket != nil {
			t.Fatalf("out-of-scope ticket: %#v, %v", ticket, err)
		}
	}

	var concurrent sync.WaitGroup
	results := make(chan bool, 2)
	for range 2 {
		concurrent.Add(1)
		go func() {
			defer concurrent.Done()
			admitted, err := repo.MarkRedeemed(ctx, order, buyer, nil, companies)
			if err != nil {
				t.Errorf("redeem: %v", err)
			}
			results <- admitted
		}()
	}
	concurrent.Wait()
	close(results)
	count := 0
	for admitted := range results {
		if admitted {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly one admission, got %d", count)
	}
}
