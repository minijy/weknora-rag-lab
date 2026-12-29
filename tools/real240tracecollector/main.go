package main

import (
	"compress/gzip"
	"fmt"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

func main() {
	root := os.Args[1]
	if err := os.MkdirAll(root, 0700); err != nil {
		panic(err)
	}
	var serial atomic.Uint64
	http.HandleFunc("/api/public/otel/v1/traces", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		var reader io.Reader = http.MaxBytesReader(w, r.Body, 32<<20)
		if r.Header.Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(reader)
			if err != nil {
				http.Error(w, "gzip", 400)
				return
			}
			defer z.Close()
			reader = z
		}
		b, err := io.ReadAll(io.LimitReader(reader, 32<<20))
		if err != nil {
			http.Error(w, "read", 400)
			return
		}
		var payload collector.ExportTraceServiceRequest
		if err = proto.Unmarshal(b, &payload); err != nil {
			http.Error(w, "protobuf", 400)
			return
		}
		encoded, err := protojson.MarshalOptions{Indent: "  ", UseProtoNames: true}.Marshal(&payload)
		if err != nil {
			http.Error(w, "json", 500)
			return
		}
		name := fmt.Sprintf("%d-%06d", time.Now().UnixNano(), serial.Add(1))
		if err = os.WriteFile(filepath.Join(root, name+".json"), encoded, 0600); err != nil {
			http.Error(w, "write", 500)
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(200)
	})
	server := &http.Server{Addr: "127.0.0.1:18454", ReadHeaderTimeout: 5 * time.Second}
	fmt.Println("Local OTLP receiver ready; no credential headers persisted.")
	if err := server.ListenAndServe(); err != nil {
		panic(err)
	}
}
