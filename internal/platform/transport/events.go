package transport

type AccountEvent struct {
	UserID    string `json:"userId,omitempty"`
	Topic     string `json:"topic"`
	ID        string `json:"id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Platform  string `json:"platform,omitempty"`
}
