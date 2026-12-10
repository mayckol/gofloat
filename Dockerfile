FROM golang:1.27.4 AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ cmd/
COPY configs/ configs/
COPY internal/ internal/
COPY pkg/ pkg/
COPY api/openapi.yaml api/spec.go api/

RUN CGO_ENABLED=0 go build -trimpath -o /api ./cmd/api \
 && CGO_ENABLED=0 go build -trimpath -o /worker ./cmd/worker \
 && CGO_ENABLED=0 go build -trimpath -o /demo ./cmd/demo

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /api /api
COPY --from=build /worker /worker
COPY --from=build /demo /demo

USER nonroot:nonroot
ENTRYPOINT ["/api"]
