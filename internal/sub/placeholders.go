package sub

import (
	"errors"
	"net/url"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/util/common"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

type subPlaceholderData struct {
	SubID   string
	Context remarkContext
	HasCtx  bool
	Escape  bool
}

type renderedSubMetadata struct {
	Title                string
	SupportURL           string
	ProfileURL           string
	Announce             string
	HappNewURL           string
	HappNewURLOverridden bool
	HappFallbackURL      string
}

func placeholderRemarkContext(data subPlaceholderData) remarkContext {
	ctx := data.Context
	if !data.HasCtx {
		ctx = remarkContext{
			client: model.Client{
				SubID: data.SubID,
			},
		}
	}
	if ctx.client.SubID == "" {
		ctx.client.SubID = data.SubID
	}
	return ctx
}

func renderSubPlaceholders(value string, data subPlaceholderData) string {
	if value == "" || !strings.Contains(value, "{") {
		return value
	}
	ctx := placeholderRemarkContext(data)
	return strings.TrimSpace(expandSubMetadataVars(value, ctx, data.Escape))
}

var subMetadataTokens = common.SubMetadataPlaceholderTokens

func expandSubMetadataVars(template string, ctx remarkContext, escape bool) string {
	return remarkVarRe.ReplaceAllStringFunc(template, func(match string) string {
		token := match[2 : len(match)-2]
		if !subMetadataTokens[token] {
			return match
		}
		value := remarkVarValue(token, ctx)
		if escape {
			return url.QueryEscape(value)
		}
		return value
	})
}

// renderHappMigrationURL expands Happ New-Url / Fallback-Url templates via the
// shared validator and fails closed on unknown, empty or invalid rendered URLs.
func renderHappMigrationURL(template string, data subPlaceholderData) (string, bool) {
	ctx := placeholderRemarkContext(data)
	rendered, err := common.RenderHappMigrationURL(template, func(token string) string {
		return remarkVarValue(token, ctx)
	})
	if err != nil || rendered == "" {
		return "", false
	}
	return rendered, true
}

// subMetadataNeedsClientContext reports whether any configured template needs a
// DB client lookup beyond {{SUB_ID}}, which is already present on the request.
func subMetadataNeedsClientContext(values ...string) bool {
	for _, value := range values {
		if !strings.Contains(value, "{{") {
			continue
		}
		for _, tok := range remarkTokens(value) {
			if subMetadataTokens[tok.name] && tok.name != "SUB_ID" {
				return true
			}
		}
	}
	return false
}

func (a *SUBController) metadataForSubRequest(getSubReq func() *SubService, subID, builtinURL string) renderedSubMetadata {
	return a.metadataForSubRequestForClient(getSubReq, subID, builtinURL, a.happConfig.AutoDetect)
}

func (a *SUBController) metadataForSubRequestForClient(getSubReq func() *SubService, subID, builtinURL string, includeHapp bool) renderedSubMetadata {
	profileURL := ""
	switch a.subProfileMode {
	case service.SubProfileModeBuiltin:
		profileURL = builtinURL
	case service.SubProfileModeCustom:
		profileURL = strings.TrimSpace(a.subProfileUrl)
	}
	var happNewURL, happFallbackURL string
	var happNewURLOverridden bool
	var context remarkContext
	var hasContext bool
	if includeHapp && a.happConfig.AutoDetect {
		happNewURL = a.happConfig.NewUrl
		happFallbackURL = a.happConfig.FallbackUrl
		if subID != "" && getSubReq != nil {
			if subReq := getSubReq(); subReq != nil {
				state, ok, err := subReq.subscriptionClientMigrationStateBySubID(subID)
				if err != nil {
					// Fail closed on DB read errors instead of falling back to global migration headers.
					logger.Warning("sub: load client record for subscription metadata:", err)
					happNewURL = ""
					happNewURLOverridden = true
				} else if ok {
					context = remarkContext{client: *state.canonical.ToClient()}
					hasContext = true
					if state.conflict {
						logger.Warning("sub: conflicting per-client migration URLs for sub_id:", subID)
						happNewURL = ""
						happNewURLOverridden = true
					} else if state.overrideURL != "" {
						happNewURL = state.overrideURL
						happNewURLOverridden = true
					}
				}
			}
		}
	}
	if !hasContext && subMetadataNeedsClientContext(a.subTitle, a.subSupportUrl, profileURL, a.subAnnounce, happNewURL, happFallbackURL) {
		var err error
		subReq := getSubReq()
		context, hasContext, err = subReq.subscriptionTemplateContextBySubID(subID)
		if err != nil {
			logger.Warning("sub: load template contexts for subscription metadata:", err)
		}
	}
	escapedData := subPlaceholderData{SubID: subID, Context: context, HasCtx: hasContext, Escape: true}
	// Disabled modes ignore the retained custom URL and never fall back to the request URL.
	profileURL = renderSubPlaceholders(profileURL, escapedData)
	data := subPlaceholderData{SubID: subID, Context: context, HasCtx: hasContext}
	renderedNewURL, _ := renderHappMigrationURL(happNewURL, data)
	renderedFallbackURL, _ := renderHappMigrationURL(happFallbackURL, data)
	return renderedSubMetadata{
		Title:                renderSubPlaceholders(a.subTitle, data),
		SupportURL:           renderSubPlaceholders(a.subSupportUrl, escapedData),
		ProfileURL:           profileURL,
		Announce:             renderSubPlaceholders(a.subAnnounce, data),
		HappNewURL:           renderedNewURL,
		HappNewURLOverridden: happNewURLOverridden,
		HappFallbackURL:      renderedFallbackURL,
	}
}

type subClientMigrationState struct {
	canonical   model.ClientRecord
	overrideURL string
	conflict    bool
}

func (s *SubService) subscriptionClientMigrationStateBySubID(subID string) (subClientMigrationState, bool, error) {
	if subID == "" {
		return subClientMigrationState{}, false, nil
	}
	db := database.GetDB()
	if db == nil {
		return subClientMigrationState{}, false, errors.New("database is not initialized")
	}
	var rows []model.ClientRecord
	if err := db.Where("sub_id = ?", subID).Order("id ASC").Find(&rows).Error; err != nil {
		return subClientMigrationState{}, false, err
	}
	if len(rows) == 0 {
		return subClientMigrationState{}, false, nil
	}
	state := subClientMigrationState{canonical: rows[0]}
	for _, r := range rows {
		override := strings.TrimSpace(r.SubMigrationUrl)
		if override == "" {
			continue
		}
		if state.overrideURL == "" {
			state.overrideURL = override
		} else if state.overrideURL != override {
			state.overrideURL = ""
			state.conflict = true
			break
		}
	}
	return state, true, nil
}

func (s *SubService) subscriptionTemplateContextBySubID(subID string) (remarkContext, bool, error) {
	state, ok, err := s.subscriptionClientMigrationStateBySubID(subID)
	if err != nil || !ok {
		return remarkContext{}, false, err
	}
	return remarkContext{client: *state.canonical.ToClient()}, true, nil
}
