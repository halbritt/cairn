package core

// CoordinationResultTask keeps one delivery's ordinary completion out of unrelated task recall.
func CoordinationResultTask(deliveryID string) string {
	return "coordination-result/" + deliveryID
}
