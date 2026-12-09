package handlers

import (
	"bytes"
	"os"
	"testing"
	"time"

	"your-project/internal/domain"
)

func TestRenderOrderPDF(t *testing.T) {
	address := "Москва, Центр студенческих инициатив"
	order := &domain.Order{
		ID: 16, Status: domain.OrderStatusPaid,
		OfferTitle: "Тест · Встреча в кампусе", CompanyName: "Демо · Стенд",
		OfferAddress: &address, CreatedAt: time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC),
		Subtotal: 450, DiscountAmount: 90, BonusAmount: 10, TotalAmount: 350,
		TicketToken: "a1b2c3d4-e5f6-47a8-b9c0-d1e2f3a4b5c6", RedeemCode: "KX7Q",
	}
	data, err := renderOrderPDF(order)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) || !bytes.Contains(data, []byte("%%EOF")) {
		t.Fatal("expected a complete PDF")
	}
	if path := os.Getenv("RECEIPT_PDF_SAMPLE_PATH"); path != "" {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
