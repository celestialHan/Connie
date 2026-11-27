FROM golang:1.26.0 AS build
WORKDIR /src
COPY go.mod go.sum ./
# The repository-root context must provide a prepared vendor tree for the offline build.
COPY vendor/ ./vendor/
COPY server/ ./server/
COPY web/ ./web/
RUN --network=none CGO_ENABLED=0 GOPROXY=off GOTOOLCHAIN=local GOCACHE=/workspace/connie/draft/.gocache \
    go build -mod=vendor -trimpath -o /out/connie-server ./server/cmd/connie-server
RUN mkdir -p /out/state/sqlite /out/state/artifacts

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/connie-server /connie-server
COPY --from=build --chown=65532:65532 /out/state/ /var/lib/connie/
USER 65532:65532
ENTRYPOINT ["/connie-server"]
