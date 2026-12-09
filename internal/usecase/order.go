package usecase

import (
    "context"
    "crypto/rand"
    "errors"
    "fmt"
    "math"
    "time"
    "your-project/internal/domain"
    "your-project/internal/repository"
    "github.com/jackc/pgx/v5"
    "github.com/jackc/pgx/v5/pgxpool"
)

type OrderUsecase struct {
    orderRepo           repository.OrderRepository
    offerRepo           repository.OfferRepository
    userRepo            repository.UserRepository
    accountRepo         repository.AccountRepository
    ledgerRepo          repository.LedgerRepository
    bonusRepo           repository.BonusRepository
    merchantAccountRepo repository.MerchantAccountRepository
    merchantTxRepo      repository.MerchantTransactionRepository
    attendeeRepo        repository.EventAttendeeRepository
    db                  *pgxpool.Pool
    notif               *NotificationUsecase
}

// SetNotifier подключает уведомления (оплата и возврат заказа).
func (u *OrderUsecase) SetNotifier(n *NotificationUsecase) { u.notif = n }

func (u *OrderUsecase) notifyOrder(ctx context.Context, order *domain.Order, typ, title, body string) {
    if u.notif == nil || order == nil {
        return
    }
    id := order.ID
    _ = u.notif.Create(ctx, CreateNotificationInput{
        UserID:        order.UserID,
        Type:          typ,
        Title:         title,
        Body:          body,
        Link:          fmt.Sprintf("/orders/%d", order.ID),
        ReferenceType: "order",
        ReferenceID:   &id,
    })
}

func NewOrderUsecase(
    orderRepo repository.OrderRepository,
    offerRepo repository.OfferRepository,
    userRepo repository.UserRepository,
    accountRepo repository.AccountRepository,
    ledgerRepo repository.LedgerRepository,
    bonusRepo repository.BonusRepository,
    merchantAccountRepo repository.MerchantAccountRepository,
    merchantTxRepo repository.MerchantTransactionRepository,
    attendeeRepo repository.EventAttendeeRepository,
    db *pgxpool.Pool,
) *OrderUsecase {
    return &OrderUsecase{
        orderRepo:           orderRepo,
        offerRepo:           offerRepo,
        userRepo:            userRepo,
        accountRepo:         accountRepo,
        ledgerRepo:          ledgerRepo,
        bonusRepo:           bonusRepo,
        merchantAccountRepo: merchantAccountRepo,
        merchantTxRepo:      merchantTxRepo,
        attendeeRepo:        attendeeRepo,
        db:                  db,
    }
}

type CreateOrderInput struct {
    RequestID string
    UserID      int64
    OfferID     int64
    LocationID  *int64
    BonusPoints float64
}

func (u *OrderUsecase) CreateOrder(ctx context.Context, input CreateOrderInput) (*domain.Order, error) {
    if len(input.RequestID) > 64 {
        return nil, errors.New("invalid request ID")
    }
    tx, err := u.db.Begin(ctx)
    if err != nil {
        return nil, err
    }
    defer tx.Rollback(ctx)

    account, err := u.accountRepo.GetByUserIDAndTypeTx(ctx, tx, input.UserID, "cash")
    if err != nil {
        return nil, errors.New("account not found")
    }

    idempotencyKey := ""
    if input.RequestID != "" {
        idempotencyKey = fmt.Sprintf("purchase:%d:%s", input.UserID, input.RequestID)
        var existingID int64
        err := tx.QueryRow(ctx, `SELECT reference_id FROM ledger_transactions
            WHERE idempotency_key = $1 AND type = 'purchase'`, idempotencyKey).Scan(&existingID)
        if err == nil {
            if err := tx.Rollback(ctx); err != nil {
                return nil, err
            }
            existing, err := u.GetOrderByID(ctx, input.UserID, existingID)
            if err != nil {
                return nil, err
            }
            if existing.OfferID != input.OfferID {
                return nil, errors.New("request ID already used for a different order")
            }
            return existing, nil
        }
        if !errors.Is(err, pgx.ErrNoRows) {
            return nil, err
        }
    }

    offer, err := u.offerRepo.GetByID(ctx, input.OfferID)
    if err != nil {
        return nil, errors.New("offer not found")
    }
    if offer.Status != "published" {
        return nil, errors.New("offer not available")
    }
    if time.Now().After(offer.EndAt) {
        return nil, errors.New("offer expired")
    }

    bonusAcc, err := u.bonusRepo.GetByUserIDTx(ctx, tx, input.UserID)
    if err != nil {
        return nil, errors.New("bonus account not found")
    }

    subtotal := offer.BasePrice
    discount := 0.0
    if offer.IsEvent {
        // Ивент: цена билета = special_price (нет — бесплатно). Скидка не применяется.
        subtotal = 0
        if offer.SpecialPrice != nil && *offer.SpecialPrice > 0 {
            subtotal = *offer.SpecialPrice
        }
    } else {
        // Раньше здесь подставлялось «1000 ₽ по умолчанию» — предложение без цены
        // продавалось за выдуманную сумму. Теперь это ошибка.
        if subtotal <= 0 {
            return nil, errors.New("у предложения не указана цена")
        }
        if offer.DiscountType == "percentage" {
            discount = subtotal * (offer.DiscountValue / 100)
        } else {
            discount = offer.DiscountValue
        }
        if discount > subtotal {
            discount = subtotal
        }
    }
    afterDiscount := subtotal - discount

    maxBonusPercent := 20
    if offer.MaxBonusPercent > 0 {
        maxBonusPercent = offer.MaxBonusPercent
    }
    maxBonus := afterDiscount * float64(maxBonusPercent) / 100
    bonusUsed := math.Min(input.BonusPoints, maxBonus)
    if bonusUsed > bonusAcc.Balance {
        bonusUsed = bonusAcc.Balance
    }
    if !offer.BonusAllowed || bonusUsed < 0 {
        bonusUsed = 0
    }

    total := afterDiscount - bonusUsed
    commission := math.Round(total * domain.CommissionRate * 100) / 100

    if total > account.Balance {
        return nil, domain.ErrInsufficientBalance
    }

    order := &domain.Order{
        UserID:         input.UserID,
        CompanyID:      companyIDValue(offer.CompanyID),
        OfferID:        input.OfferID,
        LocationID:     input.LocationID,
        Subtotal:       subtotal,
        DiscountAmount: discount,
        BonusAmount:    bonusUsed,
        TotalAmount:    total,
        Commission:     commission,
        Status:         domain.OrderStatusCreated,
        CreatedAt:      time.Now(),
    }
    if err := u.orderRepo.CreateTx(ctx, tx, order); err != nil {
        return nil, err
    }

    if idempotencyKey == "" {
        idempotencyKey = generateOrderIdempotencyKey(input.UserID, input.OfferID)
    }
    ledgerTx := &domain.LedgerTransaction{
        Type:           "purchase",
        Status:         "pending",
        IdempotencyKey: idempotencyKey,
        ReferenceType:  "order",
        ReferenceID:    order.ID,
        Description:    "Оплата заказа",
    }
    if err := u.ledgerRepo.CreateTransactionTx(ctx, tx, ledgerTx); err != nil {
        return nil, err
    }

    entry := &domain.LedgerEntry{
        TransactionID: ledgerTx.ID,
        AccountID:     account.ID,
        Amount:        -total,
    }
    if err := u.ledgerRepo.CreateEntryTx(ctx, tx, entry); err != nil {
        return nil, err
    }

    newBalance := account.Balance - total
    if err := u.accountRepo.UpdateBalanceTx(ctx, tx, account.ID, newBalance); err != nil {
        return nil, err
    }

    if bonusUsed > 0 {
        bonusTx := &domain.BonusTransaction{
            UserID:        input.UserID,
            Amount:        -bonusUsed,
            Type:          "spend",
            ReferenceType: "order",
            ReferenceID:   order.ID,
        }
        if err := u.bonusRepo.CreateTransactionTx(ctx, tx, bonusTx); err != nil {
            return nil, err
        }
        newBonus := bonusAcc.Balance - bonusUsed
        if err := u.bonusRepo.UpdateBalanceTx(ctx, tx, bonusAcc.ID, newBonus); err != nil {
            return nil, err
        }
    }

    if err := u.ledgerRepo.UpdateTransactionStatusTx(ctx, tx, ledgerTx.ID, "completed"); err != nil {
        return nil, err
    }

    if err := u.offerRepo.IncrementUsesTx(ctx, tx, offer.ID); err != nil {
        return nil, err
    }

    if offer.CompanyID != nil {
        merchantAmount := total - commission
        merchantAcc, err := u.merchantAccountRepo.GetByCompanyIDTx(ctx, tx, *offer.CompanyID)
        if err != nil {
            merchantAcc = &domain.MerchantAccount{
                CompanyID: *offer.CompanyID,
                Balance:   0,
                Currency:  "RUB",
            }
            if err := u.merchantAccountRepo.Create(ctx, merchantAcc); err != nil {
                return nil, err
            }
        }
        newMerchantBalance := merchantAcc.Balance + merchantAmount
        if err := u.merchantAccountRepo.UpdateBalanceTx(ctx, tx, merchantAcc.ID, newMerchantBalance); err != nil {
            return nil, err
        }

        merchantTx := &domain.MerchantTransaction{
            CompanyID:   *offer.CompanyID,
            OrderID:     &order.ID,
            Amount:      merchantAmount,
            Type:        "order_earning",
            Status:      "completed",
            Description: "Заработок по заказу",
        }
        if err := u.merchantTxRepo.CreateTx(ctx, tx, merchantTx); err != nil {
            return nil, err
        }
    }
    if err := tx.Commit(ctx); err != nil {
        return nil, err
    }

    return order, nil
}

func (u *OrderUsecase) GetUserOrders(ctx context.Context, userID int64) ([]domain.Order, error) {
    return u.orderRepo.GetByUserID(ctx, userID)
}

func (u *OrderUsecase) UpdateOrderStatus(ctx context.Context, orderID int64, newStatus string) error {
    if newStatus == domain.OrderStatusRefunded || newStatus == domain.OrderStatusCancelled {
        return errors.New("use the refund or cancellation operation")
    }
    order, err := u.orderRepo.GetByID(ctx, orderID)
    if err != nil {
        return errors.New("order not found")
    }

    if !domain.IsValidOrderTransition(order.Status, newStatus) {
        return fmt.Errorf("invalid status transition: %s -> %s", order.Status, newStatus)
    }

    changed, err := u.orderRepo.TransitionStatus(ctx, nil, orderID, order.Status, newStatus)
    if err == nil && !changed {
        return errors.New("order status changed")
    }
    return err
}

func (u *OrderUsecase) CancelOrder(ctx context.Context, userID, orderID int64) error {
    order, err := u.orderRepo.GetByID(ctx, orderID)
    if err != nil {
        return errors.New("order not found")
    }
    if order.UserID != userID {
        return errors.New("access denied")
    }

    if order.Status != domain.OrderStatusCreated {
        return errors.New("order cannot be cancelled in current status")
    }

    return u.reverseOrder(ctx, order, domain.OrderStatusCancelled, "отмена покупателем")
}

// OrderAmount — сумма заказа к оплате (для журнала).
func (u *OrderUsecase) OrderAmount(ctx context.Context, orderID int64) float64 {
    if o, err := u.orderRepo.GetByID(ctx, orderID); err == nil && o != nil {
        return o.TotalAmount
    }
    return 0
}

// RefundOrder – возврат средств по заказу (только для paid или completed)
func (u *OrderUsecase) RefundOrder(ctx context.Context, orderID int64, reason string) error {
    order, err := u.orderRepo.GetByID(ctx, orderID)
    if err != nil {
        return errors.New("order not found")
    }

    // 2. Проверяем, можно ли делать возврат
    if order.Status != domain.OrderStatusPaid && order.Status != domain.OrderStatusCompleted {
        return errors.New("order cannot be refunded in current status")
    }

    return u.reverseOrder(ctx, order, domain.OrderStatusRefunded, reason)
}

// RefundAtDoor only applies to a ticket that has not been used.
func (u *OrderUsecase) RefundAtDoor(ctx context.Context, orderID int64, reason string) error {
    order, err := u.orderRepo.GetByID(ctx, orderID)
    if err != nil {
        return errors.New("order not found")
    }
    if order.Status != domain.OrderStatusPaid {
        return errors.New("order is not eligible for refund at the door")
    }
    return u.reverseOrder(ctx, order, domain.OrderStatusRefunded, reason)
}

func (u *OrderUsecase) reverseOrder(ctx context.Context, order *domain.Order, status, reason string) error {
    tx, err := u.db.Begin(ctx)
    if err != nil {
        return err
    }
    defer tx.Rollback(ctx)

    changed, err := u.orderRepo.TransitionStatus(ctx, tx, order.ID, order.Status, status)
    if err != nil {
        return err
    }
    if !changed {
        return errors.New("order status changed")
    }

    account, err := u.accountRepo.GetByUserIDAndTypeTx(ctx, tx, order.UserID, "cash")
    if err != nil {
        return errors.New("account not found")
    }
    newBalance := account.Balance + order.TotalAmount
    if err := u.accountRepo.UpdateBalanceTx(ctx, tx, account.ID, newBalance); err != nil {
        return err
    }

    // 4. Создаём ledger-транзакцию типа refund
    idempotencyKey := fmt.Sprintf("order-reversal:%d", order.ID)
    ledgerTx := &domain.LedgerTransaction{
        Type:           "refund",
        Status:         "pending",
        IdempotencyKey: idempotencyKey,
        ReferenceType:  "order",
        ReferenceID:    order.ID,
        Description:    "Возврат по заказу: " + reason,
    }
    if err := u.ledgerRepo.CreateTransactionTx(ctx, tx, ledgerTx); err != nil {
        return err
    }

    entry := &domain.LedgerEntry{
        TransactionID: ledgerTx.ID,
        AccountID:     account.ID,
        Amount:        order.TotalAmount,
    }
    if err := u.ledgerRepo.CreateEntryTx(ctx, tx, entry); err != nil {
        return err
    }

    if err := u.ledgerRepo.UpdateTransactionStatusTx(ctx, tx, ledgerTx.ID, "completed"); err != nil {
        return err
    }

    // 5. Возвращаем бонусы (если использовались)
    if order.BonusAmount > 0 {
        bonusAcc, err := u.bonusRepo.GetByUserIDTx(ctx, tx, order.UserID)
        if err != nil {
            return errors.New("bonus account not found")
        }
        bonusTx := &domain.BonusTransaction{
            UserID:        order.UserID,
            Amount:        order.BonusAmount,
            Type:          "refund",
            ReferenceType: "order",
            ReferenceID:   order.ID,
        }
        if err := u.bonusRepo.CreateTransactionTx(ctx, tx, bonusTx); err != nil {
            return err
        }
        newBonus := bonusAcc.Balance + order.BonusAmount
        if err := u.bonusRepo.UpdateBalanceTx(ctx, tx, bonusAcc.ID, newBonus); err != nil {
            return err
        }
    }

    // 6. Списываем деньги с merchant-счёта
    merchantAmount := order.TotalAmount - order.Commission
    merchantAcc, err := u.merchantAccountRepo.GetByCompanyIDTx(ctx, tx, order.CompanyID)
    if err == nil && merchantAcc != nil {
        newMerchantBalance := merchantAcc.Balance - merchantAmount
        if err := u.merchantAccountRepo.UpdateBalanceTx(ctx, tx, merchantAcc.ID, newMerchantBalance); err != nil {
            return err
        }

        merchantTx := &domain.MerchantTransaction{
            CompanyID:   order.CompanyID,
            OrderID:     &order.ID,
            Amount:      -merchantAmount,
            Type:        "refund",
            Status:      "completed",
            Description: "Возврат по заказу",
        }
        if err := u.merchantTxRepo.CreateTx(ctx, tx, merchantTx); err != nil {
            return err
        }
    }

    if err := tx.Commit(ctx); err != nil {
        return err
    }
    u.notifyOrder(ctx, order, domain.NotifOrderRefunded, fmt.Sprintf("Возврат по заказу № %06d", order.ID),
        fmt.Sprintf("%.0f ₽ вернулись на кошелёк.", order.TotalAmount))
    return nil
}

func generateOrderIdempotencyKey(userID, offerID int64) string {
    b := make([]byte, 16)
    rand.Read(b)
    return fmt.Sprintf("order-%d-%d-%x", userID, offerID, b)
}

// GetOrderByID возвращает заказ по ID с проверкой принадлежности пользователю
func (u *OrderUsecase) GetOrderByID(ctx context.Context, userID, orderID int64) (*domain.Order, error) {
    order, err := u.orderRepo.GetByID(ctx, orderID)
    if err != nil {
        return nil, errors.New("order not found")
    }
    if order.UserID != userID {
        return nil, errors.New("access denied")
    }
    return order, nil
}

// ConfirmOrderPayment подтверждает оплату заказа (created → paid) от имени пользователя
func (u *OrderUsecase) ConfirmOrderPayment(ctx context.Context, userID, orderID int64) error {
    order, err := u.orderRepo.GetByID(ctx, orderID)
    if err != nil {
        return errors.New("order not found")
    }
    if order.UserID != userID {
        return errors.New("access denied")
    }
    if order.Status == domain.OrderStatusPaid {
        return nil
    }
    if order.Status != domain.OrderStatusCreated {
        return errors.New("order already processed")
    }
    changed, err := u.orderRepo.TransitionStatus(ctx, nil, orderID, domain.OrderStatusCreated, domain.OrderStatusPaid)
    if err != nil {
        return err
    }
    if !changed {
        return errors.New("order status changed")
    }

    // Если это ивент — регистрируем участника как going
    offer, err := u.offerRepo.GetByID(ctx, order.OfferID)
    if err == nil && offer != nil && offer.IsEvent {
        _ = u.attendeeRepo.Upsert(ctx, &domain.EventAttendee{
            EventID: offer.ID,
            UserID:  userID,
            Status:  domain.AttendeeGoing,
            OrderID: &orderID,
        })
    }
    if offer != nil && offer.IsEvent {
        if order.TotalAmount > 0 {
            u.notifyOrder(ctx, order, domain.NotifOrderPaid, fmt.Sprintf("Билет на «%s» оплачен", offer.Title), "Чек с кодом — в разделе «Заказы».")
        }
    } else {
        u.notifyOrder(ctx, order, domain.NotifOrderPaid, fmt.Sprintf("Заказ № %06d оплачен", order.ID), "Чек с кодом — в разделе «Заказы».")
    }
    return nil
}


// companyIDValue безопасно разыменовывает *int64, возвращая 0 при nil
func companyIDValue(p *int64) int64 {
    if p == nil {
        return 0
    }
    return *p
}
