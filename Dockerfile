FROM golang:1.27.4-bookworm AS builder
WORKDIR /src
COPY go.mod main.go ./
COPY web ./web
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /movecar .

FROM scratch
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /movecar /movecar
EXPOSE 8080
ENTRYPOINT ["/movecar"]
