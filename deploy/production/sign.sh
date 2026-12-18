#!/bin/sh
set -eu
cd "${OUTPUT:-dist/production}"
case "$1" in
    sign)
        sha256sum -c SHA256SUMS
        openssl pkeyutl -sign -rawin -inkey "${RELEASE_SIGNING_KEY:?missing Ed25519 key}" -in SHA256SUMS -out SHA256SUMS.sig
        ;;
    verify)
        openssl pkeyutl -verify -rawin -pubin -inkey "${RELEASE_VERIFY_KEY:?missing trusted public key}" -in SHA256SUMS -sigfile SHA256SUMS.sig
        sha256sum -c SHA256SUMS
        ;;
    *) exit 2 ;;
esac
