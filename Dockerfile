FROM golang:1.24 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/manager ./cmd && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/fakequobyte ./test/fakequobyte/cmd

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/manager /manager
# Only used by the e2e fake mode; tiny, and keeps CI to a single image.
COPY --from=build /out/fakequobyte /fakequobyte
USER 65532:65532
ENTRYPOINT ["/manager"]
