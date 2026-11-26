package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"time"

	"branchask/internal/config"
)

const DefaultResendEndpoint = "https://api.resend.com/emails"

// Client sends transactional emails via Resend's REST API using standard net/http.
type Client struct {
	Endpoint   string
	HTTPClient *http.Client
}

// NewClient initializes a lightweight Resend HTTP client with a 10-second timeout.
func NewClient() *Client {
	return &Client{
		Endpoint: DefaultResendEndpoint,
		HTTPClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

type resendRequest struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	HTML    string   `json:"html"`
	Text    string   `json:"text"`
}

type resendErrorResponse struct {
	Message string `json:"message"`
	Name    string `json:"name"`
}

// Send dispatches an email through the Resend API.
func (c *Client) Send(ctx context.Context, apiKey, from, to, subject, htmlBody, textBody string) error {
	apiKey = strings.TrimSpace(apiKey)
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if apiKey == "" || from == "" || to == "" {
		return fmt.Errorf("Resend API key, from address, and recipient are required")
	}

	payload, err := json.Marshal(resendRequest{
		From:    from,
		To:      []string{to},
		Subject: subject,
		HTML:    htmlBody,
		Text:    textBody,
	})
	if err != nil {
		return err
	}

	endpoint := strings.TrimSpace(c.Endpoint)
	if endpoint == "" {
		endpoint = DefaultResendEndpoint
	}
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "BranchAsk/1.0")

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to reach Resend API: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	var apiErr resendErrorResponse
	if err := json.Unmarshal(bodyBytes, &apiErr); err == nil && strings.TrimSpace(apiErr.Message) != "" {
		return fmt.Errorf("Resend API error (%d): %s", resp.StatusCode, strings.TrimSpace(apiErr.Message))
	}
	raw := strings.TrimSpace(string(bodyBytes))
	if raw != "" {
		return fmt.Errorf("Resend API error (%d): %s", resp.StatusCode, raw)
	}
	return fmt.Errorf("Resend API error (%d)", resp.StatusCode)
}

// BuildTestEmail constructs a verification email sent to the admin.
func BuildTestEmail(appName, themeColor, toEmail string) (subject, htmlBody, textBody string) {
	subject = fmt.Sprintf("[%s] Test email configuration", appName)
	safeApp := html.EscapeString(appName)
	safeRecipient := html.EscapeString(toEmail)
	color := sanitizeThemeColor(themeColor)

	htmlBody = wrapEmailHTML(safeApp, color,
		"Resend email is working",
		fmt.Sprintf(`<p style="margin:0 0 14px;color:#334155;font-size:15px;line-height:1.6;">This test email confirms that <strong>%s</strong> can send team invitations and password reset links to <strong>%s</strong> via Resend.</p>`, safeApp, safeRecipient),
		"", "",
		"You can safely delete this message.",
	)
	textBody = fmt.Sprintf("%s — Test email configuration\n\nThis test email confirms that %s can send team invitations and password reset links to %s via Resend.\n", appName, appName, toEmail)
	return subject, htmlBody, textBody
}

// BuildInviteEmail constructs a branded magic invitation email (7-day expiry).
func BuildInviteEmail(appName, themeColor, inviteURL string) (subject, htmlBody, textBody string) {
	subject = fmt.Sprintf("You're invited to join %s", appName)
	safeApp := html.EscapeString(appName)
	safeURL := html.EscapeString(inviteURL)
	color := sanitizeThemeColor(themeColor)

	htmlBody = wrapEmailHTML(safeApp, color,
		fmt.Sprintf("You're invited to %s", safeApp),
		fmt.Sprintf(`<p style="margin:0 0 14px;color:#334155;font-size:15px;line-height:1.6;">An administrator has invited you to collaborate on surveys and feedback in <strong>%s</strong>. Click the button below to set your password and activate your account.</p>`, safeApp),
		safeURL, "Accept invitation",
		"This single-use invitation link expires in 7 days. If you weren't expecting this invite, you can ignore this email.",
	)
	textBody = fmt.Sprintf("You're invited to %s\n\nAccept your invitation and set your password using this link (expires in 7 days):\n%s\n\nIf you weren't expecting this invite, you can safely ignore this email.\n", appName, inviteURL)
	return subject, htmlBody, textBody
}

// BuildPasswordResetEmail constructs a branded password reset email (1-hour expiry).
func BuildPasswordResetEmail(appName, themeColor, resetURL string) (subject, htmlBody, textBody string) {
	subject = fmt.Sprintf("Reset your %s password", appName)
	safeApp := html.EscapeString(appName)
	safeURL := html.EscapeString(resetURL)
	color := sanitizeThemeColor(themeColor)

	htmlBody = wrapEmailHTML(safeApp, color,
		"Reset your password",
		fmt.Sprintf(`<p style="margin:0 0 14px;color:#334155;font-size:15px;line-height:1.6;">We received a request to reset the password for your <strong>%s</strong> account. Click the button below to choose a new password.</p>`, safeApp),
		safeURL, "Reset password",
		"This single-use link expires in 1 hour. If you did not request a password reset, you can safely ignore this email — your password will remain unchanged.",
	)
	textBody = fmt.Sprintf("Reset your %s password\n\nChoose a new password using this link (expires in 1 hour):\n%s\n\nIf you did not request a password reset, you can safely ignore this email.\n", appName, resetURL)
	return subject, htmlBody, textBody
}

func sanitizeThemeColor(c string) string {
	c = strings.TrimSpace(c)
	if c == "" {
		return "#0f766e"
	}
	return html.EscapeString(c)
}

func wrapEmailHTML(safeApp, safeColor, safeHeading, bodyParagraphsHTML, safeActionURL, safeActionLabel, safeFooterNote string) string {
	btnFG, _ := config.ComputeThemeContrast(safeColor)
	var actionBlock string
	if safeActionURL != "" && safeActionLabel != "" {
		actionBlock = fmt.Sprintf(`
			<div style="margin:24px 0;">
				<a href="%s" style="display:inline-block;background:%s;color:%s;text-decoration:none;font-weight:600;font-size:15px;padding:12px 22px;border-radius:10px;">%s</a>
			</div>
			<p style="margin:0 0 16px;color:#64748b;font-size:13px;line-height:1.5;word-break:break-all;">
				Or copy this link into your browser:<br>
				<a href="%s" style="color:%s;text-decoration:underline;">%s</a>
			</p>`,
			safeActionURL, safeColor, btnFG, safeActionLabel, safeActionURL, safeColor, safeActionURL,
		)
	}

	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"></head>
<body style="margin:0;padding:32px 16px;background:#f8fafc;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;color:#0f172a;">
  <div style="max-width:520px;margin:0 auto;background:#ffffff;border:1px solid #e2e8f0;border-radius:16px;overflow:hidden;box-shadow:0 4px 16px rgba(15,23,42,0.05);">
    <div style="height:4px;background:%s;"></div>
    <div style="padding:28px 28px 24px;">
      <div style="font-size:13px;font-weight:700;letter-spacing:0.03em;text-transform:uppercase;color:%s;margin-bottom:10px;">%s</div>
      <h1 style="margin:0 0 14px;font-size:20px;line-height:1.3;color:#0f172a;">%s</h1>
      %s
      %s
      <hr style="border:0;border-top:1px solid #e2e8f0;margin:20px 0 14px;">
      <p style="margin:0;color:#64748b;font-size:13px;line-height:1.5;">%s</p>
    </div>
  </div>
</body>
</html>`,
		safeColor, safeColor, safeApp, safeHeading, bodyParagraphsHTML, actionBlock, html.EscapeString(safeFooterNote),
	)
}
