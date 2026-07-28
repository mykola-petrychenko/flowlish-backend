# --- Етап 1: Збірка (Builder) ---
# Використовуємо офіційний образ Go, версія з вашого go.mod
FROM golang:1.24.5-alpine AS builder

WORKDIR /app

# Копіюємо файли модулів та завантажуємо залежності
COPY go.mod go.sum ./
RUN go mod download

# Копіюємо весь інший код
COPY . .

# !!! КЛЮЧОВИЙ КРОК !!!
# Ми компілюємо ТІЛЬКИ ваш API сервер
RUN CGO_ENABLED=0 GOOS=linux go build -v -o /server ./cmd/api/main.go

# --- Етап 2: Фінал (Final) ---
# Використовуємо мінімальний образ
FROM alpine:latest

# Копіюємо ТІЛЬКИ скомпільований бінарний файл
COPY --from=builder /server /server

# Cloud Run очікує порт 8080 (ваш config.go також очікує 8080)
EXPOSE 8080

# Команда для запуску вашого API
CMD ["/server"]