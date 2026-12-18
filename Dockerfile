# syntax=docker/dockerfile:1
# RepoContainer — dibuild sepenuhnya di dalam Docker (tidak perlu Go di komputer host)

# ---- Tahap 1: test & compile ----
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN go vet ./... && go test ./...
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/repocontainer .

# ---- Tahap 2: runtime + Docker CLI (untuk fitur validasi build) ----
# Image docker:cli berisi Docker CLI & buildx; daemon-nya dipakai lewat socket yang di-mount
# (lihat docker-compose.yml). Berjalan sebagai root karena socket Docker hanya bisa diakses root.
FROM docker:28-cli
COPY --from=build /out/repocontainer /usr/local/bin/repocontainer
ENV PORT=8080
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/repocontainer"]
