package investigations

import "time"

// SetCheckTimingsForTest shortens the pause between two tries of the
// start-up check and the time limit of one. Call it before
// CheckInvestigator.
func (s *RunService) SetCheckTimingsForTest(pause, timeout time.Duration) {
	s.checkPause, s.checkTimeout = pause, timeout
}

// ReportNotificationForTest is reportNotification.
var ReportNotificationForTest = reportNotification
