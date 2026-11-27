# Build a static binary, then run it on a minimal image (CA certificates
# included for calling Salesforce over HTTPS; zoneinfo is compiled in).

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /octopus ./cmd/octopus

# Runs as root: Fly mounts volumes owned by root, and the checkpoint is written
# to /data. The image has no shell or package manager.
FROM gcr.io/distroless/static-debian12
COPY --from=build /octopus /octopus
EXPOSE 8080
ENTRYPOINT ["/octopus"]
