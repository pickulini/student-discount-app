package handlers

import (
	"bytes"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/goregular"

	"your-project/internal/domain"
	"your-project/internal/repository/postgres"
	"your-project/internal/third_party/qrcode"
)

func (h *CabinetHandler) OrderPDF(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.uid(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	order, err := h.orderUC.GetOrderByID(r.Context(), userID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "order not found")
		return
	}
	data, err := renderOrderPDF(order)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Не удалось сформировать PDF")
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=receipt-%d.pdf", id))
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = w.Write(data)
}

func renderOrderPDF(order *domain.Order) ([]byte, error) {
	doc := fpdf.New("P", "mm", "A5", "")
	doc.AddUTF8FontFromBytes("Go", "", goregular.TTF)
	doc.SetMargins(15, 15, 15)
	doc.SetAutoPageBreak(false, 0)
	doc.SetTitle(fmt.Sprintf("Чек заказа № %06d", order.ID), true)
	doc.AddPage()
	doc.SetFillColor(250, 247, 239)
	doc.Rect(0, 0, 148, 210, "F")
	doc.SetTextColor(28, 25, 23)
	doc.SetFont("Go", "", 25)
	doc.CellFormat(118, 12, "СТУДЕНТ−%", "", 1, "C", false, 0, "")
	doc.SetTextColor(149, 49, 37)
	doc.SetFontSize(11)
	doc.CellFormat(118, 8, fmt.Sprintf("ЧЕК ЗАКАЗА № %06d", order.ID), "", 1, "C", false, 0, "")
	status := map[string]string{
		domain.OrderStatusPaid: "Оплачено", domain.OrderStatusCompleted: "Погашено",
		domain.OrderStatusCreated: "Ожидает оплаты", domain.OrderStatusRefunded: "Возврат",
		domain.OrderStatusCancelled: "Отменено",
	}[order.Status]
	if status == "" {
		status = "Недействителен"
	}
	doc.CellFormat(118, 7, status+" · "+postgres.StartOfDayMSK(order.CreatedAt).Format("02.01.2006"), "", 1, "C", false, 0, "")
	doc.Ln(4)

	doc.SetTextColor(28, 25, 23)
	doc.SetFontSize(15)
	receiptPDFText(doc, order.OfferTitle, 2)
	doc.SetFontSize(10)
	receiptPDFText(doc, order.CompanyName, 1)
	if order.OfferAddress != nil {
		receiptPDFText(doc, *order.OfferAddress, 2)
	}
	doc.Ln(5)
	rule := func() {
		doc.SetDrawColor(157, 145, 130)
		doc.SetDashPattern([]float64{1.5, 1.6}, 0)
		y := doc.GetY()
		doc.Line(15, y, 133, y)
		doc.Ln(3)
	}
	row := func(label string, amount float64, size float64) {
		doc.SetFontSize(size)
		doc.CellFormat(61, 8, label, "", 0, "L", false, 0, "")
		doc.CellFormat(57, 8, fmt.Sprintf("%.2f руб.", amount), "", 1, "R", false, 0, "")
	}
	rule()
	row("Стоимость", order.Subtotal, 11)
	if order.DiscountAmount > 0 {
		row("Скидка", -order.DiscountAmount, 11)
	}
	if order.BonusAmount > 0 {
		row("Бонусы", -order.BonusAmount, 11)
	}
	rule()
	row("ИТОГО", order.TotalAmount, 17)
	doc.Ln(4)
	if order.Status == domain.OrderStatusPaid && order.TicketToken != "" {
		qr, err := qrcode.New(order.TicketToken, qrcode.Medium)
		if err != nil {
			return nil, err
		}
		bitmap := qr.Bitmap()
		const size, left = 44.0, 52.0
		top := doc.GetY()
		unit := size / float64(len(bitmap))
		doc.SetFillColor(255, 255, 255)
		doc.Rect(left, top, size, size, "F")
		doc.SetFillColor(17, 17, 17)
		for y, line := range bitmap {
			for x, filled := range line {
				if filled {
					doc.Rect(left+float64(x)*unit, top+float64(y)*unit, unit, unit, "F")
				}
			}
		}
		doc.SetY(top + size + 3)
		doc.SetFontSize(11)
		doc.CellFormat(118, 7, postgres.FormatOrderCode(order.ID, order.RedeemCode), "", 1, "C", false, 0, "")
		doc.SetFontSize(9)
		doc.CellFormat(118, 6, "Покажите QR или код на входе", "", 1, "C", false, 0, "")
	}
	doc.SetY(193)
	doc.SetFontSize(9)
	doc.SetTextColor(105, 96, 86)
	doc.CellFormat(118, 7, "Подтверждение заказа в приложении", "", 1, "C", false, 0, "")
	var output bytes.Buffer
	if err := doc.Output(&output); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func receiptPDFText(doc *fpdf.Fpdf, value string, maxLines int) {
	value = strings.Join(strings.Fields(value), " ")
	lines := doc.SplitText(value, 118)
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		last := []rune(lines[maxLines-1])
		for len(last) > 0 && doc.GetStringWidth(string(last)+"…") > 115 {
			last = last[:len(last)-1]
		}
		lines[maxLines-1] = string(last) + "…"
	}
	for _, line := range lines {
		doc.CellFormat(118, 6, line, "", 1, "C", false, 0, "")
	}
}
