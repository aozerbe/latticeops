package locale

func init() {
	RegisterAll(map[string]map[Lang]string{
		"report.severity.critical":     {En: "CRITICAL"},
		"report.severity.high":         {En: "HIGH"},
		"report.severity.medium":       {En: "MEDIUM"},
		"report.severity.low":          {En: "LOW"},
		"report.severity.info":         {En: "INFO"},
		"report.status.pending":        {En: "pending"},
		"report.status.confirmed":      {En: "confirmed"},
		"report.status.fixed":          {En: "fixed"},
		"report.status.false_positive": {En: "false_positive"},
		"report.status.accepted_risk":  {En: "accepted_risk"},
		"report.status.open":           {En: "open"},
		"report.status.resolved":       {En: "resolved"},
		"language must be one of %s":   {En: "language must be one of %s"},
	})
}
