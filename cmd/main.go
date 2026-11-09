// Command marshrutka-plus — HTTP-точка входа диспетчерской.
//
// Поднимает панель, фоновые задачи и HTTP-сервер с graceful shutdown.
package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/analytics"
	"github.com/MrPrograMax/marshrutka-plus/internal/config"
	"github.com/MrPrograMax/marshrutka-plus/internal/flightstatus"
	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/notify"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
	"github.com/MrPrograMax/marshrutka-plus/internal/services"
	"github.com/MrPrograMax/marshrutka-plus/internal/web"

	_ "github.com/jackc/pgx/v5/stdlib" // регистрирует драйвер database/sql "pgx"
)

func main() {
	cfg := config.Load()
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})))

	if err := run(cfg); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(cfg config.Config) error {
	// Без DATABASE_URL сервер отвечает 503, включая проверку готовности.
	var db *sql.DB
	if cfg.DatabaseURL != "" {
		var err error
		db, err = sql.Open(cfg.DBDriver, cfg.DatabaseURL)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz(db))

	if db != nil {
		flights := repositories.NewPostgresFlightRepository(db)
		bookings := repositories.NewPostgresBookingRepository(db)
		vehicles := repositories.NewPostgresVehicleRepository(db)
		drivers := repositories.NewPostgresDriverRepository(db)
		dispatches := repositories.NewPostgresDispatchRepository(db)
		users := repositories.NewPostgresUserRepository(db)
		notifications := repositories.NewPostgresNotificationRepository(db)
		boardViews := make(map[flightstatus.BoardMode]*flightstatus.Feed)
		if cfg.BoardURL != "" {
			for _, mode := range []flightstatus.BoardMode{flightstatus.BoardArrivals, flightstatus.BoardDepartures, flightstatus.BoardAll} {
				boardViews[mode] = flightstatus.NewFeed(flightstatus.NewNorilskBoard(cfg.BoardURL, mode))
			}
		}
		var notifier *notify.Service
		if cfg.NotifyDemo {
			notifier = notify.NewService(notifications, bookings, dispatches, vehicles, flights, stubSenders(), notifyConfig(cfg))
			slog.Warn("демонстрация уведомлений: звонки и сообщения не отправляются")
		}
		panel, err := web.New(web.Deps{
			Audit:         repositories.NewPostgresAuditRepository(db),
			Flights:       flights,
			Bookings:      bookings,
			Vehicles:      vehicles,
			Drivers:       drivers,
			Dispatches:    dispatches,
			Users:         users,
			Notifications: notifications,
			Booking:       services.NewBookingService(bookings),
			Dispatch:      services.NewDispatchService(dispatches, bookings),
			Auth:          services.NewAuthService(users),
			Analytics:     analytics.New(db),
			Notify:        notifier,
			NotifyDemo:    cfg.NotifyDemo,
			BoardViews:    boardViews,
			SessionTTL:    cfg.SessionTTL,
			SecureCookies: cfg.SecureCookies,
		})
		if err != nil {
			return err
		}
		panel.Register(mux)

		// Опрос табло — только если задан BOARD_URL; иначе ручной режим (решение №17).
		if len(boardViews) > 0 {
			startBoardPoller(ctx, boardViews[flightstatus.BoardArrivals], flights, cfg.BoardInterval,
				boardViews[flightstatus.BoardDepartures], boardViews[flightstatus.BoardAll])
		}
		// Планировщик каскада «подана» (решения №3, №19).
		if notifier != nil {
			startNotifyScheduler(ctx, notifier, cfg.NotifyTick)
		}
	} else {
		mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "БД не настроена: задайте DATABASE_URL", http.StatusServiceUnavailable)
		})
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           web.Protect(mux),
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("http server listening", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		slog.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// startBoardPoller раз в interval подтягивает статусы рейсов с табло на рейсы дня.
// Ошибки логируются, опрос продолжается — изящная деградация к ручному режиму
// (решение №17). Останавливается вместе с ctx. ПД в логи не попадают.
func startBoardPoller(ctx context.Context, board flightstatus.Board, flights repositories.FlightRepository, interval time.Duration, views ...*flightstatus.Feed) {
	krat := time.FixedZone("KRAT", 7*3600)
	sync := func() {
		n, err := flightstatus.Sync(ctx, board, flights, time.Now().In(krat))
		if err != nil {
			slog.Warn("синк табло", "err", err)
		} else if n > 0 {
			slog.Info("синк табло", "обновлено", n)
		}
		for _, view := range views {
			if _, err := view.Arrivals(ctx); err != nil {
				slog.Warn("обновление раздела табло", "err", err)
			}
		}
	}
	go func() {
		tick := time.NewTicker(interval)
		defer tick.Stop()
		sync() // первый прогон сразу, не дожидаясь тика
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				sync()
			}
		}
	}()
}

// stubSenders — заглушки каналов уведомлений (реальные адаптеры — по ключам заказчика).
// Только для APP_NOTIFY_DEMO=true: «доставлено» имитируется на первом канале.
func stubSenders() map[models.NotificationChannel]notify.Sender {
	return map[models.NotificationChannel]notify.Sender{
		models.NotifyBot:      notify.LogSender{Channel: "bot", Result: notify.Delivered},
		models.NotifyRobocall: notify.LogSender{Channel: "robocall", Result: notify.Delivered},
		models.NotifySMS:      notify.LogSender{Channel: "sms", Result: notify.Delivered},
	}
}

// notifyConfig собирает параметры каскада из конфига приложения.
func notifyConfig(cfg config.Config) notify.Config {
	c := notify.DefaultConfig()
	c.Buffer = cfg.NotifyBuffer
	return c
}

// startNotifyScheduler раз в interval обрабатывает созревшие уведомления «подана».
// Останавливается вместе с ctx; ошибки логируются, ПД в логи не попадают.
func startNotifyScheduler(ctx context.Context, svc *notify.Service, interval time.Duration) {
	go func() {
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if n, err := svc.Tick(ctx); err != nil {
					slog.Warn("планировщик уведомлений", "err", err)
				} else if n > 0 {
					slog.Info("уведомления обработаны", "n", n)
				}
			}
		}
	}()
}

// healthz отвечает 200 только при настроенной и доступной БД.
func healthz(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if db == nil {
			http.Error(w, "db not configured", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			http.Error(w, "db unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
}
