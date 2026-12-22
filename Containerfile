# Akvarelo as a static binary in a distroless image.
# Build: podman build -t akvarelo:dev .
# Run:   podman run --rm -p 8080:8080 akvarelo:dev -demo

FROM docker.io/library/golang:1.27-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=0.1.0-dev
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/ ./cmd/akvarelo && \
    mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/akvarelo /usr/local/bin/
# A new named volume on /data takes this owner, so Akvarelo can write its database.
COPY --from=build --chown=65532:65532 /out/data /data
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/akvarelo"]
CMD ["-demo", "-listen", ":8080"]
