FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH=arm64

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN mkdir -p /out/data && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/photo-vault ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot

WORKDIR /app
COPY --from=builder /out/photo-vault /app/photo-vault
COPY --from=builder --chown=65532:65532 /out/data /app/data

VOLUME ["/app/data"]
EXPOSE 8080

USER nonroot:nonroot
ENTRYPOINT ["/app/photo-vault"]
