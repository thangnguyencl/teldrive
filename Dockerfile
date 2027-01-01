# Dedicated build image for the teldrive fork (thangnguyencl/teldrive).
#
# The UI bundle is expected to be already present in ui/dist before this
# Dockerfile runs (the GitHub Actions workflow checks out teldrive-ui, builds
# it with vite and copies dist/ into ui/dist). See .github/workflows/build-docker.yml
# and the plain go build variant if you prefer a single-stage image.
#
# Build: docker build -t ghcr.io/thangnguyencl/teldrive:latest .

FROM golang:1.25-alpine AS builder

WORKDIR /src

RUN apk add --no-cache git

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# internal/api is generated (gitignored), generate it inside the builder image.
RUN go generate ./...

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o /teldrive .

FROM alpine:3.22

RUN apk add --no-cache ca-certificates tzdata postgresql17-client

COPY --from=builder /teldrive /teldrive

EXPOSE 8080

ENTRYPOINT ["/teldrive", "run"]
