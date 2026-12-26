package proxy

import (
	"strconv"

	"cloud.google.com/go/ai/generativelanguage/apiv1beta/generativelanguagepb"
	"cloud.google.com/go/aiplatform/apiv1beta1/aiplatformpb"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// geminiSafetyStops are the finish reasons with which vendor stops a Gemini
// answer for what it says, nil for a vendor that is not Google's. The Google AI
// client asks for enums as numbers, and Google AI and Vertex number them
// differently (Candidate.FinishReason in google/ai/generativelanguage/v1beta
// and google/cloud/aiplatform/v1). A name counts as well.
func geminiSafetyStops(vendor models.Vendor) map[string]bool {
	switch vendor {
	case models.GOOGLEAI:
		return googleAISafetyStops
	case models.VERTEX:
		return vertexSafetyStops
	}
	return nil
}

var (
	googleAISafetyStops = safetyStops(generativelanguagepb.Candidate_FinishReason_value, map[string]int32{
		// The pinned SDK's enum ends at OTHER (5), so these numbers are copied
		// from google/ai/generativelanguage/v1beta/generative_service.proto.
		"LANGUAGE": 6, "BLOCKLIST": 7, "PROHIBITED_CONTENT": 8, "SPII": 9,
		"IMAGE_SAFETY": 11, "IMAGE_PROHIBITED_CONTENT": 14, "IMAGE_RECITATION": 17,
	}, "SAFETY")
	vertexSafetyStops = safetyStops(aiplatformpb.Candidate_FinishReason_value, nil,
		"SAFETY", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "MODEL_ARMOR",
		// Only in Vertex's REST reference, which gives no numbers.
		"IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION")
)

// safetyStops is the set of the reasons named, with their numbers where the
// SDK's enum has them, and of those in lacking, with the numbers given.
func safetyStops(sdk, lacking map[string]int32, names ...string) map[string]bool {
	stops := map[string]bool{}
	for _, name := range names {
		stops[name] = true
		if number, ok := sdk[name]; ok { // else 0 would stand for it: unspecified
			stops[strconv.Itoa(int(number))] = true
		}
	}
	for name, number := range lacking {
		stops[name], stops[strconv.Itoa(int(number))] = true, true
	}
	return stops
}
