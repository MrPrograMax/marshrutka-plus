// Command adduser — админ-инструмент провижна учётных записей (решение №18).
//
// Саморегистрации в системе нет: первого супер-пользователя и любые учётки
// заводят этой утилитой. Строка подключения — из DATABASE_URL; пароль — из
// переменной ADDUSER_PASSWORD либо запрашивается в stdin (не эхом не скрывается,
// поэтому запускать в доверенной среде).
//
// Пример:
//
//	DATABASE_URL=... go run ./cmd/adduser -login=admin -role=super -name="Админ"
package main

import (
	"bufio"
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
	"github.com/MrPrograMax/marshrutka-plus/internal/services"

	_ "github.com/jackc/pgx/v5/stdlib" // регистрирует драйвер database/sql "pgx"
)

// allowedRoles — роли, которые можно завести (пассажир — не аккаунт).
var allowedRoles = map[string]models.Role{
	"super":    models.RoleSuper,
	"manager":  models.RoleManager,
	"operator": models.RoleOperator,
	"driver":   models.RoleDriver,
}

func main() {
	login := flag.String("login", "", "логин (уникальный)")
	roleFlag := flag.String("role", "", "роль: super|manager|operator|driver")
	name := flag.String("name", "", "имя сотрудника (необязательно)")
	flag.Parse()

	if err := run(*login, *roleFlag, *name); err != nil {
		fmt.Fprintln(os.Stderr, "ошибка:", err)
		os.Exit(1)
	}
}

func run(login, roleName, name string) error {
	role, ok := allowedRoles[roleName]
	if !ok {
		return fmt.Errorf("роль должна быть одной из: super, manager, operator, driver")
	}
	if login == "" {
		return fmt.Errorf("нужен -login")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return fmt.Errorf("задайте DATABASE_URL")
	}
	password, err := readPassword()
	if err != nil {
		return err
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("нет связи с БД: %w", err)
	}

	auth := services.NewAuthService(repositories.NewPostgresUserRepository(db))
	id, err := auth.CreateUser(ctx, login, password, role, name)
	if err != nil {
		return err
	}
	fmt.Printf("создан пользователь #%d: %s (%s)\n", id, login, role)
	return nil
}

// readPassword берёт пароль из ADDUSER_PASSWORD либо читает строку из stdin.
func readPassword() (string, error) {
	if p := os.Getenv("ADDUSER_PASSWORD"); p != "" {
		return p, nil
	}
	fmt.Fprint(os.Stderr, "Пароль: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", fmt.Errorf("не удалось прочитать пароль: %w", err)
	}
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return "", fmt.Errorf("пустой пароль")
	}
	return password, nil
}
