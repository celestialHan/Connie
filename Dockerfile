FROM golang:1.26.0 AS build
WORKDIR /src
COPY go.mod go.sum ./
# The repository-root context must provide a prepared vendor tree for the offline build.
COPY vendor/ ./vendor/
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY web/ ./web/
COPY skills/ ./skills/
RUN --network=none CGO_ENABLED=0 GOPROXY=off GOTOOLCHAIN=local \
    go build -mod=vendor -trimpath -o /out/connie ./cmd/connie
RUN mkdir -p /out/state/sqlite /out/state/artifacts
RUN mkdir -m 0700 /out/state/message-attachments

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/connie /connie
COPY --from=build --chown=65532:65532 /out/state/ /var/lib/connie/
USER 65532:65532
ENTRYPOINT ["/connie"]
CMD ["server"]
