package runtime

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"agentflow/internal/domain"
)

// CodeBuddyCredentialRejectionMessage identifies the attempted issuing site
// without repeating provider text or any part of the credential.
func CodeBuddyCredentialRejectionMessage(credential CodeBuddyCredential, status int) string {
	if domain.CodeBuddyUsesEnterpriseEndpoint(strings.TrimSpace(credential.InternetEnvironment)) {
		return fmt.Sprintf("CodeBuddy 企业服务拒绝了 API Key（HTTP %d）。请核对企业版本、服务地址、密钥和模型权限，再测试连接。", status)
	}
	if strings.TrimSpace(credential.BaseURL) != "" {
		return fmt.Sprintf("The custom gateway rejected the CodeBuddy API Key (HTTP %d). Check the gateway's Base URL, key, and model permissions, then test the connection.", status)
	}
	site := "the international site"
	switch strings.TrimSpace(credential.InternetEnvironment) {
	case "internal":
		site = "the China site"
	case "ioa":
		site = "iOA"
	}
	if credential.Sponsored {
		return fmt.Sprintf("The %s rejected the platform's shared CodeBuddy API Key (HTTP %d). Contact an administrator to check the issuing site and model permissions.", site, status)
	}
	detail := "authentication failed"
	if status == http.StatusForbidden {
		detail = "access denied; also confirm the Key's model permissions"
	}
	return fmt.Sprintf("CodeBuddy API Key on %s: %s (HTTP %d). A Key is only valid on the site that issued it. Check the site and key in your personal settings, then test the connection.", site, detail, status)
}

var codeBuddyCredentialStatus = regexp.MustCompile(`(?i)\b(?:HTTP(?:/[0-9.]+)?\s+|status(?:\s+code)?[\s:=]+)(40[13])\b`)

// ExplainCodeBuddyCredentialRejection normalizes a terminal authentication
// error from a node's CLI. A successful report may cite an HTTP error as
// evidence, so only a bare rejection frame is recognized outside an error.
func ExplainCodeBuddyCredentialRejection(credential CodeBuddyCredential, output string, err error) error {
	status := ""
	if err != nil {
		text := strings.ToLower(err.Error())
		if strings.Contains(text, "codebuddy") || strings.Contains(text, "api key") || strings.Contains(text, "model service") {
			if match := codeBuddyCredentialStatus.FindStringSubmatch(text); len(match) > 1 {
				status = match[1]
			}
		}
	}
	if status == "" {
		text := strings.TrimSpace(output)
		code, _, _ := strings.Cut(text, " ")
		if len(text) < 120 && !strings.ContainsAny(text, "\r\n") && (code == "401" || code == "403") {
			status = code
		}
	}
	if status == "" {
		return err
	}
	code, _ := strconv.Atoi(status)
	return errors.New(CodeBuddyCredentialRejectionMessage(credential, code))
}
