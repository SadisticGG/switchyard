FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY bench/upstream ./bench/upstream
RUN CGO_ENABLED=0 go build -trimpath -o /out/upstream ./bench/upstream

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/upstream /upstream
ENTRYPOINT ["/upstream"]
