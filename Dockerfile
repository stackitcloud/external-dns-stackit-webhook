FROM gcr.io/distroless/static-debian13:nonroot

COPY external-dns-stackit-webhook /external-dns-stackit-webhook

USER nonroot:nonroot

ENTRYPOINT ["/external-dns-stackit-webhook"]
