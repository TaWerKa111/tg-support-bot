FROM golang:1.26.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /support-bot . \
    && mkdir -p /state/data && chown -R 10001:10001 /state

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /state /state
COPY --from=build /support-bot /support-bot
ENV DATA_DIR=/state/data
USER 10001:10001
ENTRYPOINT ["/support-bot"]
