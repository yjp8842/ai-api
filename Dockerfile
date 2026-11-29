# AI-API: the open API Facade in one small image.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ai-api ./cmd/ai-api

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata wget && adduser -D -H -u 10001 aiapi
WORKDIR /app
COPY --from=build /out/ai-api /app/ai-api
ENV AIAPI_ADDR=:8081 \
    AIAPI_ENV_FILE=/app/no-env-file
USER aiapi
EXPOSE 8081
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8081/v1/status || exit 1
ENTRYPOINT ["/app/ai-api"]
