package vertex

// Tyk: this file is not in upstream langchaingo.
//
// Gemini 3 thought signatures for the Vertex client (see
// ../thought_signature_json.go). The vertexai client's Part has no field for
// a signature, so it is carried past the client below it: over gRPC by
// interceptors that move it between the protobuf Part (thought_signature) and
// the function call's args (googleai.ThoughtSignatureArg); over REST by
// googleai.SignatureTransport, which does the same on the JSON.

import (
	"context"
	"encoding/base64"
	"reflect"

	pb "cloud.google.com/go/aiplatform/apiv1beta1/aiplatformpb"
	"cloud.google.com/go/vertexai/genai"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/structpb"
)

// signatureOptions returns the client options that carry thought signatures
// for a client built from opts: an HTTP client with SignatureTransport when
// opts select REST (genai.WithREST), else gRPC interceptors.
func signatureOptions(ctx context.Context, opts []option.ClientOption) ([]option.ClientOption, error) {
	if usesREST(opts) {
		o, err := googleai.SignatureHTTPClientOption(ctx, opts, pb.Candidate_FinishReason_value)
		if err != nil {
			return nil, err
		}
		return []option.ClientOption{o}, nil
	}
	return []option.ClientOption{
		option.WithGRPCDialOption(grpc.WithChainUnaryInterceptor(signatureUnaryInterceptor)),
		option.WithGRPCDialOption(grpc.WithChainStreamInterceptor(signatureStreamInterceptor)),
	}, nil
}

// usesREST reports whether opts hold genai.WithREST.
func usesREST(opts []option.ClientOption) bool {
	rest := reflect.TypeOf(genai.WithREST())
	for _, o := range opts {
		if reflect.TypeOf(o) == rest {
			return true
		}
	}
	return false
}

// signatureUnaryInterceptor restores the signatures on a GenerateContent
// request and carries them on its response.
func signatureUnaryInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if r, ok := req.(*pb.GenerateContentRequest); ok {
		restoreSignaturesPB(r)
	}
	err := invoker(ctx, method, req, reply, cc, opts...)
	if r, ok := reply.(*pb.GenerateContentResponse); ok && err == nil {
		carrySignaturesPB(r)
	}
	return err
}

// signatureStreamInterceptor does the same for StreamGenerateContent.
func signatureStreamInterceptor(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	s, err := streamer(ctx, desc, cc, method, opts...)
	if err != nil {
		return nil, err
	}
	return signatureStream{s}, nil
}

type signatureStream struct{ grpc.ClientStream }

func (s signatureStream) SendMsg(m any) error {
	if r, ok := m.(*pb.GenerateContentRequest); ok {
		restoreSignaturesPB(r)
	}
	return s.ClientStream.SendMsg(m)
}

func (s signatureStream) RecvMsg(m any) error {
	err := s.ClientStream.RecvMsg(m)
	if r, ok := m.(*pb.GenerateContentResponse); ok && err == nil {
		carrySignaturesPB(r)
	}
	return err
}

// carrySignaturesPB moves each functionCall part's thought signature into the
// call's args under ThoughtSignatureArg, base64-encoded as on the REST API.
func carrySignaturesPB(resp *pb.GenerateContentResponse) {
	for _, c := range resp.GetCandidates() {
		for _, p := range c.GetContent().GetParts() {
			fc := p.GetFunctionCall()
			if fc == nil || len(p.GetThoughtSignature()) == 0 {
				continue
			}
			if fc.Args == nil {
				fc.Args = &structpb.Struct{}
			}
			if fc.Args.Fields == nil {
				fc.Args.Fields = map[string]*structpb.Value{}
			}
			fc.Args.Fields[googleai.ThoughtSignatureArg] = structpb.NewStringValue(base64.StdEncoding.EncodeToString(p.ThoughtSignature))
			p.ThoughtSignature = nil
		}
	}
}

// restoreSignaturesPB puts the thought signatures back on a request's
// role:model functionCall parts, as googleai.RestoreThoughtSignaturesJSON
// does on the JSON: a call's args[ThoughtSignatureArg] moves onto its part,
// and a model turn's first call with nothing to restore gets the placeholder
// (googleai.PlaceholderAllowed). The reserved key is removed from every call.
func restoreSignaturesPB(req *pb.GenerateContentRequest) {
	placeholder := googleai.PlaceholderAllowed(req.GetModel())
	for _, c := range req.GetContents() {
		isModel := c.GetRole() == "model"
		first := true
		for _, p := range c.GetParts() {
			fc := p.GetFunctionCall()
			if fc == nil {
				continue
			}
			var sig []byte
			if v, present := fc.GetArgs().GetFields()[googleai.ThoughtSignatureArg]; present {
				delete(fc.Args.Fields, googleai.ThoughtSignatureArg)
				if s, ok := v.GetKind().(*structpb.Value_StringValue); ok && len(s.StringValue) <= googleai.MaxThoughtSignatureBytes {
					sig = decodeSignature(s.StringValue)
				}
			}
			if !isModel {
				continue
			}
			switch {
			case len(sig) > 0:
				p.ThoughtSignature = sig
			case first && placeholder && len(p.GetThoughtSignature()) == 0:
				p.ThoughtSignature = decodeSignature(googleai.PlaceholderThoughtSignature)
			}
			first = false
		}
	}
}

// decodeSignature decodes a signature as the REST API reads a bytes field:
// standard or URL-safe base64, padded or not. nil if it is neither.
func decodeSignature(s string) []byte {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b
		}
	}
	return nil
}
