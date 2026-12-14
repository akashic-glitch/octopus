# Build a static binary, then run it on a minimal image (CA certificates
# included for calling Salesforce over HTTPS; zoneinfo is compiled in).
# CMD picks the program: octopus (default) or babyshark (fly.babyshark.toml
# sets it).

ARG CMD=octopus

FROM golang:1.27-alpine AS build
ARG CMD
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /app ./cmd/${CMD}

# Runs as root: Fly mounts volumes owned by root, and the checkpoint (state)
# is written to /data. The image has no shell or package manager.
FROM gcr.io/distroless/static-debian12
COPY --from=build /app /app
EXPOSE 8080
ENTRYPOINT ["/app"]
