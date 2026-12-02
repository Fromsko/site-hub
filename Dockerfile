FROM golang:1.26.4-alpine3.24 AS builder
WORKDIR /app

# 安装 CGO/SQLite 编译依赖与 zip（用于构建内嵌 skill.zip）
RUN apk add --no-cache gcc musl-dev sqlite-dev bash zip

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# 生成带版本号的多平台 CLI + Skill 压缩包并内嵌进服务端二进制
RUN bash scripts/package-skill.sh && \
    CGO_ENABLED=1 GOOS=linux go build -ldflags="-s -w" -o sitehub-server ./cmd/server

FROM alpine:latest
RUN apk --no-cache add ca-certificates tzdata sqlite curl
WORKDIR /app

COPY --from=builder /app/sitehub-server /app/sitehub-server
RUN mkdir -p /app/data/sites /app/data/artifacts

EXPOSE 9010
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD curl -sf http://127.0.0.1:9010/healthz || exit 1

CMD ["/app/sitehub-server"]
