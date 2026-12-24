# ---- build ----
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/b2me ./cmd/server

# ---- run: a minimal image with no shell, running as a non-root user ----
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/b2me /b2me
ENV PORT=8080
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/b2me"]
