#!/bin/sh
# Generate a sample configuration file.
go run . -launch=false -gen-conf-file nvdaRemoteServer.json -cert-file cert.pem -key-file cert.pem -log-file nvdaRemoteServer.log
