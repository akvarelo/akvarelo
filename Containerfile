# Akvarelo as a single static binary in a distroless image.
# Build: podman build -t akvarelo:dev .
# Run:   podman run --rm -p 8080:8080 akvarelo:dev -demo

FROM docker.io/library/golang:1.27-alpine AS build
WORKDIR /src

# Dependencies are vendored into the repo, so the build needs no network.
COPY . .
ARG VERSION=0.1.0-dev
RUN CGO_ENABLED=0 go build -mod=vendor -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/akvarelo ./cmd/akvarelo

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/akvarelo /usr/local/bin/akvarelo
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/akvarelo"]
CMD ["-demo", "-listen", ":8080"]
