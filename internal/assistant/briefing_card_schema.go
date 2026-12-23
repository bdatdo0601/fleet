package assistant

func sanitizePreparedCardFields(dec *triageDecisionItem) {
	if dec == nil {
		return
	}
	dec.Headline = polishBriefingHeadline(dec.Headline)
	dec.Summary = polishBriefingSummary(dec.Summary, dec.Headline)
	dec.LiveStatus = polishBriefingLiveStatus(dec.LiveStatus)
	dec.SuggestedAction = polishBriefingSuggestedAction(dec.SuggestedAction)
	dec.PriorityReason = polishBriefingPriorityReason(dec.PriorityReason)
	dec.WatchCondition = polishBriefingWatchCondition(dec.WatchCondition)
}
