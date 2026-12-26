package proxy

import "github.com/TykTechnologies/midsommar/v2/models"

// geminiSafetyStops are the finish reasons with which vendor stops a Gemini
// answer for safety, nil for a vendor that is not Google's. The Google AI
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
	googleAISafetyStops = map[string]bool{
		"SAFETY": true, "3": true,
		"BLOCKLIST": true, "7": true,
		"PROHIBITED_CONTENT": true, "8": true,
		"SPII": true, "9": true,
		"IMAGE_SAFETY": true, "11": true,
		"IMAGE_PROHIBITED_CONTENT": true, "14": true,
	}
	vertexSafetyStops = map[string]bool{
		"SAFETY": true, "3": true,
		"BLOCKLIST": true, "6": true,
		"PROHIBITED_CONTENT": true, "7": true,
		"SPII": true, "8": true,
		"MODEL_ARMOR": true, "10": true,
	}
)
