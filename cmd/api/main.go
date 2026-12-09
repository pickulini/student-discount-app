package main

import (
    "your-project/internal/journal"
    "your-project/internal/transport/http/middleware"
    "context"
    "fmt"
    "your-project/internal/domain"
    "log"
    "net/http"
    "os"
    "os/signal"
    "time"

    "your-project/internal/config"
    "your-project/internal/infrastructure/crypto"
    "your-project/internal/repository/postgres"
    transport "your-project/internal/transport/http"
    "your-project/internal/transport/http/handlers"
    "your-project/internal/usecase"
    "your-project/internal/sse"
	"your-project/internal/worker"
)

func main() {
    cfg := config.Load()

    ctx := context.Background()
    db, err := postgres.NewDB(ctx, cfg.DatabaseURL)
    if err != nil {
        log.Fatal(err)
    }
    defer db.Close()

    // Репозитории
    userRepo := postgres.NewUserRepo(db)
    sessionRepo := postgres.NewSessionRepo(db)
    studentVerifRepo := postgres.NewStudentVerificationRepo(db)
    uniRepo := postgres.NewUniversityRepo(db)
    orderRepo := postgres.NewOrderRepo(db)
    accountRepo := postgres.NewAccountRepo(db)
    ledgerRepo := postgres.NewLedgerRepo(db)
    bonusRepo := postgres.NewBonusRepo(db)
    referralRepo := postgres.NewReferralRepo(db)
    companyRepo := postgres.NewCompanyRepo(db)
    locationRepo := postgres.NewLocationRepo(db)
    offerRepo := postgres.NewOfferRepo(db)
    ticketRepo := postgres.NewSupportTicketRepo(db)
    msgRepo := postgres.NewSupportMessageRepo(db)
    companyUserRepo := postgres.NewCompanyUserRepo(db)
    paymentRepo := postgres.NewPaymentRepo(db)
    merchantAccountRepo := postgres.NewMerchantAccountRepo(db)
    merchantTxRepo := postgres.NewMerchantTransactionRepo(db)
    settlementRepo := postgres.NewSettlementRepo(db)
    auditRepo := postgres.NewAuditRepo(db)

    // Запускаем фоновые воркеры
    worker.StartVerificationExpiryWorker(context.Background(), studentVerifRepo)
    notificationRepo := postgres.NewNotificationRepo(db)
	worker.StartNotificationCleanupWorker(context.Background(), notificationRepo)
    antifraudRepo := postgres.NewAntifraudRepo(db)
    tagRepo := postgres.NewTagRepo(db)
    friendshipRepo := postgres.NewFriendshipRepo(db)
	companySubRepo := postgres.NewCompanySubscriptionRepo(db)
	eventAttendeeRepo := postgres.NewEventAttendeeRepo(db)
		sseHub := sse.NewHub()

    _ = settlementRepo // пока не используется напрямую

    hasher := crypto.NewPasswordHasher(cfg.Argon2Time, cfg.Argon2Memory, cfg.Argon2Threads, cfg.Argon2KeyLen)
    jwtManager := crypto.NewJWTManager(cfg.JWTSecret, cfg.JWTExpiryMin)

    // Usecases
    authUsecase := usecase.NewAuthUsecase(
        userRepo, sessionRepo, studentVerifRepo, uniRepo,
        accountRepo, bonusRepo, referralRepo, antifraudRepo,
        hasher, jwtManager, cfg.FrontendURL,
    )
    middleware.SessionAlive = authUsecase.SessionAlive
    userUsecase := usecase.NewUserUsecase(userRepo, accountRepo, bonusRepo, ledgerRepo, studentVerifRepo, companyRepo, friendshipRepo)
    companyUsecase := usecase.NewCompanyUsecase(companyRepo, locationRepo, offerRepo, uniRepo)
    orderUsecase := usecase.NewOrderUsecase(orderRepo, offerRepo, userRepo, accountRepo, ledgerRepo, bonusRepo, merchantAccountRepo, merchantTxRepo, eventAttendeeRepo, db.Pool)
    paymentUsecase := usecase.NewPaymentUsecase(accountRepo, ledgerRepo, bonusRepo, paymentRepo, db.Pool, cfg.PaymentWebhookSecret)
    referralUsecase := usecase.NewReferralUsecase(referralRepo, userRepo)
	notificationUsecase := usecase.NewNotificationUsecase(notificationRepo, userRepo, sseHub)
    orderUsecase.SetNotifier(notificationUsecase)
    worker.StartBonusCreditWorker(context.Background(), referralRepo, bonusRepo, func(ctx context.Context, rw domain.ReferralReward) {
        title := fmt.Sprintf("Начислено %.0f бонусов за приглашённого друга", rw.Amount)
        if ru, err := userRepo.GetByID(ctx, rw.ReferredUserID); err == nil && ru != nil && ru.Username != nil {
            title += " @" + *ru.Username
        }
        _ = notificationUsecase.Create(ctx, usecase.CreateNotificationInput{UserID: rw.ReferrerID, Type: "bonus_credited", Title: title, Link: "/wallet"})
    })
    supportUsecase := usecase.NewSupportUsecase(ticketRepo, msgRepo, userRepo, notificationUsecase)
    adminUsecase := usecase.NewAdminUsecase(userRepo, companyRepo, locationRepo, offerRepo, studentVerifRepo, accountRepo, bonusRepo, referralRepo, tagRepo, companyUserRepo, notificationUsecase, companySubRepo, db.Pool)
    merchantUsecase := usecase.NewMerchantUsecase(companyRepo, locationRepo, offerRepo, companyUserRepo, userRepo, merchantAccountRepo, merchantTxRepo, tagRepo, notificationUsecase, db.Pool)
    auditUsecase := usecase.NewAuditUsecase(auditRepo)
    tagUsecase := usecase.NewTagUsecase(tagRepo)
    friendUsecase := usecase.NewFriendUsecase(friendshipRepo, userRepo, notificationUsecase)
	subscriptionUsecase := usecase.NewSubscriptionUsecase(companySubRepo, companyRepo, userRepo)
	eventUsecase := usecase.NewEventUsecase(offerRepo, orderUsecase, userRepo, eventAttendeeRepo, friendshipRepo, companySubRepo, notificationUsecase)

    // Handlers
    walletHandler := handlers.NewWalletHandler(accountRepo, bonusRepo)
    adminHandler := handlers.NewAdminHandler(adminUsecase)
    supportHandler := handlers.NewSupportHandler(supportUsecase)
    merchantHandler := handlers.NewMerchantHandler(merchantUsecase)
    paymentHandler := handlers.NewPaymentHandler(paymentUsecase, cfg.DemoPaymentsEnabled)
    auditHandler := handlers.NewAuditHandler(auditUsecase)
    tagHandler := handlers.NewTagHandler(tagUsecase)
    friendHandler := handlers.NewFriendHandler(friendUsecase)
	subscriptionHandler := handlers.NewSubscriptionHandler(subscriptionUsecase)
	eventHandler := handlers.NewEventHandler(eventUsecase)
	notificationHandler := handlers.NewNotificationHandler(notificationUsecase)
    uploadHandler := handlers.NewUploadHandler("/app/uploads")
    cabinetRepo := postgres.NewCabinetRepo(db)
    worker.StartEventReminderWorker(context.Background(), cabinetRepo, notificationUsecase)
    cabinetHandler := handlers.NewCabinetHandler(cabinetRepo, offerRepo, companyUsecase, orderUsecase, subscriptionUsecase)
    adminRepo := postgres.NewAdminRepo(db)
    journal.SetSink(adminRepo.WriteJournal)
    cabinetHandler.Admin = handlers.NewAdminCabinetHandler(adminRepo)
    cabinetHandler.Admin.Cab = cabinetRepo

    router := transport.NewRouterProto(
        authUsecase,
        userUsecase,
        companyUsecase,
        orderUsecase,
        paymentUsecase,
        referralUsecase,
        supportUsecase,
        merchantUsecase,
        walletHandler,
        adminHandler,
        supportHandler,
        merchantHandler,
        paymentHandler,
        auditUsecase,
        auditHandler,
        tagHandler,
        subscriptionHandler,
        eventHandler,
        notificationHandler,
        friendHandler,
        uploadHandler,
        cabinetHandler,
        userRepo,
        jwtManager,
        cfg.FrontendURL,
        cfg.LoginRateLimitPerMin,
    )

    srv := &http.Server{
        Addr:         cfg.AppPort,
        Handler:      router,
        ReadTimeout:  15 * time.Second,
        WriteTimeout: 15 * time.Second,
    }

    go func() {
        log.Printf("Server started on %s", cfg.AppPort)
        if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
            log.Fatal(err)
        }
    }()

    quit := make(chan os.Signal, 1)
    signal.Notify(quit, os.Interrupt)
    <-quit
    ctxShutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    if err := srv.Shutdown(ctxShutdown); err != nil {
        log.Fatal("Server forced shutdown:", err)
    }
}
