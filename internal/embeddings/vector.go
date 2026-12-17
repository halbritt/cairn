package embeddings

import "math"

// Normalize returns a unit-length copy, or a zero vector for zero input.
func Normalize(v []float32) []float32 {
	sum := normSquared(v)
	out := make([]float32, len(v))
	if sum == 0 {
		return out
	}
	scale := 1 / math.Sqrt(sum)
	for i, x := range v {
		out[i] = float32(float64(x) * scale)
	}
	return out
}

func normSquared(v []float32) float64 {
	sum := 0.0
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	return sum
}

func cosine(a, b []float32) float64 {
	sum := 0.0
	for i, x := range a {
		sum += float64(x) * float64(b[i])
	}
	return sum / math.Sqrt(normSquared(a)*normSquared(b))
}
