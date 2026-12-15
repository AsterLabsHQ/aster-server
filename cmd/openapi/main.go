// Command openapi streams the linked HTTP descriptors to render.py. It must
// remain buildable without the embedded OpenAPI file or the server package.
package main

import (
	"log"
	"os"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	pb "google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

func main() {
	var set descriptorpb.FileDescriptorSet
	wireRegistry().RangeFiles(func(file pb.FileDescriptor) bool {
		switch {
		case strings.HasPrefix(string(file.Package()), "aster."),
			file.Path() == "google/api/http.proto", file.Path() == "google/api/annotations.proto":
			set.File = append(set.File, protodesc.ToFileDescriptorProto(file))
		}
		return true
	})
	data, err := proto.Marshal(&set)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := os.Stdout.Write(data); err != nil {
		log.Fatal(err)
	}
}
