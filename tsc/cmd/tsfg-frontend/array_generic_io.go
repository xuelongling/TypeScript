// SPDX-License-Identifier: Apache-2.0
// Strict v8 boundary does not reinterpret or forward to the retired profile.
package main

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/typescript-go/internal/json"
)

type arrayGenericProfile struct {
	version              int
	declarationsVersion  string
	declarations, schema []byte
}

var arrayGenericV8 = arrayGenericProfile{8, "minimal-arrays-v8", arrayGenericDeclarations, arrayGenericSchema}
var arrayGenericV9 = arrayGenericProfile{9, "minimal-arrays-v9", arrayGenericV9Declarations, arrayGenericV9Schema}
var arrayGenericV10 = arrayGenericProfile{10, "minimal-arrays-v10", arrayGenericV10Declarations, arrayGenericV10Schema}
var arrayGenericV11 = arrayGenericProfile{11, "minimal-arrays-v11", arrayGenericV11Declarations, arrayGenericV11Schema}

func decodeArrayGenericRequest(data []byte) (arrayFactsRequest, error) {
	return decodeArrayGenericProfileRequest(data, arrayGenericV8)
}

func decodeArrayGenericProfileRequest(data []byte, profile arrayGenericProfile) (arrayFactsRequest, error) {
	label := "v" + strconv.Itoa(profile.version)
	var r arrayFactsRequest
	if err := genericJSONPreflight(data, arrayFactsPolicy(false)); err != nil {
		return r, arrayFactsJSONError(err)
	}
	if err := arrayFactsRequestArrayLimit(data, 64); err != nil {
		return r, err
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		return r, arrayFactsError("canonical", label+" JCS plus one LF required", nil)
	}
	raw := data[:len(data)-1]
	canonical := json.Value(bytes.Clone(raw))
	if err := canonical.Canonicalize(); err != nil || !bytes.Equal(raw, canonical) {
		return r, arrayFactsError("canonical", label+" exact JCS required", err)
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, arrayFactsError("schema", label+" request DTO", err)
	}
	encoded, err := arrayFactsCanonical(r)
	if err != nil {
		return r, err
	}
	if !bytes.Equal(encoded, raw) || r.Family != "tsfg.array-facts-request-candidate" || r.Version != profile.version {
		return r, arrayFactsError("schema", label+" exact fields and version", nil)
	}
	return r, nil
}
func arrayGenericInput(input arrayFactsInput, hostDeclarations ...string) (request, error) {
	return arrayGenericProfileInput(input, arrayGenericV8, hostDeclarations...)
}

func arrayGenericProfileInput(input arrayFactsInput, profile arrayGenericProfile, hostDeclarations ...string) (request, error) {
	label := "v" + strconv.Itoa(profile.version)
	var r request
	root, dts := input.SourceRoot, input.SourceRoot+"/"+profile.declarationsVersion+".d.ts"
	if !arrayFactsPath(root) || !arrayFactsPath(input.RootFile) || !strings.HasPrefix(input.RootFile, root+"/") || strings.HasSuffix(input.RootFile, ".d.ts") || !strings.HasSuffix(input.RootFile, ".ts") || len(input.Files) < 2 || len(input.Files) > 64 || input.Declarations.Version != profile.declarationsVersion || len(input.Declarations.Paths) != 1 || input.Declarations.Paths[0] != dts || !input.Config.Strict || !input.Config.NoEmit || input.Config.AllowJS {
		return r, arrayFactsError("input", label+" source/config/declarations closure", nil)
	}
	seen := map[string]bool{}
	for i, f := range input.Files {
		if !arrayFactsPath(f.Path) || !strings.HasPrefix(f.Path, root+"/") || !strings.HasSuffix(f.Path, ".ts") || f.Path != dts && strings.HasSuffix(f.Path, ".d.ts") && !slices.Contains(hostDeclarations, f.Path) || i > 0 && input.Files[i-1].Path >= f.Path || !utf8.ValidString(f.Content) || len(f.Content) > 1048576 || f.SHA256 != arrayFactsSHA([]byte(f.Content)) {
			return r, arrayFactsError("input", label+" exact sorted original files", nil)
		}
		for prior := range seen {
			if strings.HasPrefix(f.Path, prior+"/") || strings.HasPrefix(prior, f.Path+"/") {
				return r, arrayFactsError("input", "source path ancestry", nil)
			}
		}
		if f.Path == dts && !bytes.Equal([]byte(f.Content), profile.declarations) {
			return r, arrayFactsError("identity", label+" pinned declaration bytes", nil)
		}
		seen[f.Path] = true
		r.Files = append(r.Files, inputFile{Path: f.Path, Content: f.Content})
	}
	if !seen[input.RootFile] || !seen[dts] {
		return r, arrayFactsError("input", label+" missing root/declarations", nil)
	}
	r.SourceRoot, r.RootFile = root, input.RootFile
	r.Declarations.Version = input.Declarations.Version
	r.Declarations.Paths = append([]string{}, input.Declarations.Paths...)
	r.Config.Strict, r.Config.NoEmit = true, true
	return r, nil
}
func runArrayGenericCandidate(ctx context.Context, input io.Reader, output io.Writer) error {
	return runArrayGenericProfile(ctx, input, output, arrayGenericV8)
}

func runArrayGenericProfile(ctx context.Context, input io.Reader, output io.Writer, profile arrayGenericProfile) error {
	label := "v" + strconv.Itoa(profile.version)
	data, err := io.ReadAll(io.LimitReader(arrayFactsReader{ctx, input}, arrayFactsMaxBytes+1))
	if err != nil {
		return arrayFactsError("io", label+" request read", err)
	}
	if err := ctx.Err(); err != nil {
		return arrayFactsError("canceled", label+" request read", err)
	}
	r, err := decodeArrayGenericProfileRequest(data, profile)
	if err != nil {
		return err
	}
	owned, err := arrayGenericProfileInput(r.Input, profile)
	if err != nil {
		return err
	}
	payload, err := projectArrayGenericProfile(ctx, owned, r.Input, profile)
	if err != nil {
		return err
	}
	schema := "sha256:" + arrayFactsSHA(profile.schema)
	canonical, err := arrayFactsCanonical(payload)
	if err != nil {
		return err
	}
	packet := arrayGenericPackage{Family: "tsfg.array-facts-package-candidate", Version: profile.version, SchemaHash: schema, RequestID: "sha256:" + arrayFactsSHA(append([]byte("tsfg.array-facts.request."+label+"\x00"), data...)), PackageID: "sha256:" + arrayFactsSHA(append([]byte("tsfg.array-facts.package."+label+"\x00"+schema+"\x00"), canonical...)), Payload: payload}
	encoded, err := arrayFactsCanonical(packet)
	if err != nil {
		return err
	}
	if len(encoded) >= arrayFactsMaxBytes {
		return arrayFactsError("limit", label+" complete packet bytes", nil)
	}
	if err := ctx.Err(); err != nil {
		return arrayFactsError("canceled", label+" before write", err)
	}
	encoded = append(encoded, '\n')
	n, err := output.Write(encoded)
	if err != nil {
		return arrayFactsError("io", label+" packet write", err)
	}
	if n != len(encoded) {
		return arrayFactsError("io", label+" short packet write", io.ErrShortWrite)
	}
	if err := ctx.Err(); err != nil {
		return arrayFactsError("canceled", label+" after write", err)
	}
	return nil
}
