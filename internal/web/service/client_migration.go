package service

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/util/common"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	ClientMigrationModeTemplate = "template"
	ClientMigrationModeMapping  = "mapping"
	ClientMigrationModeClear    = "clear"

	ClientMigrationScopeSelected = "selected"
	ClientMigrationScopeAll      = "all"

	ClientMigrationStatusReady     = "ready"
	ClientMigrationStatusClear     = "clear"
	ClientMigrationStatusUnchanged = "unchanged"
	ClientMigrationStatusUnmatched = "unmatched"
	ClientMigrationStatusInvalid   = "invalid"

	maxMigrationEntries      = 50000
	maxMigrationPreviewItems = 200
)

type ClientMigrationMappingEntry struct {
	SubID string `json:"subId" example:"abcd1234"`
	URL   string `json:"url" example:"https://remna.example.com/api/sub/token"`
}

type ClientMigrationRequest struct {
	Mode         string                        `json:"mode" example:"template"`
	Scope        string                        `json:"scope,omitempty" example:"selected"`
	Emails       []string                      `json:"emails,omitempty" example:"[\"alice@example.com\"]"`
	URL          string                        `json:"url,omitempty" example:"https://new.example.com/sub/{{SUB_ID}}"`
	Entries      []ClientMigrationMappingEntry `json:"entries,omitempty"`
	ImportData   string                        `json:"importData,omitempty"`
	ImportFormat string                        `json:"importFormat,omitempty" example:"auto"`
}

type ClientMigrationPreviewItem struct {
	Email       string `json:"email,omitempty" example:"alice@example.com"`
	SubID       string `json:"subId,omitempty" example:"abcd1234"`
	CurrentURL  string `json:"currentUrl,omitempty"`
	TargetURL   string `json:"targetUrl,omitempty"`
	ResolvedURL string `json:"resolvedUrl,omitempty"`
	Status      string `json:"status" example:"ready"`
	Reason      string `json:"reason,omitempty"`
}

type ClientMigrationPreviewResponse struct {
	Mode            string                       `json:"mode" example:"template"`
	Scope           string                       `json:"scope,omitempty" example:"selected"`
	TotalTargeted   int                          `json:"totalTargeted" example:"2"`
	ReadyCount      int                          `json:"readyCount" example:"2"`
	ClearCount      int                          `json:"clearCount" example:"0"`
	UnchangedCount  int                          `json:"unchangedCount" example:"0"`
	UnmatchedCount  int                          `json:"unmatchedCount" example:"0"`
	InvalidCount    int                          `json:"invalidCount" example:"0"`
	CanApply        bool                         `json:"canApply" example:"true"`
	Warnings        []string                     `json:"warnings,omitempty"`
	GlobalNewURL    string                       `json:"globalNewUrl,omitempty"`
	GlobalNewDomain string                       `json:"globalNewDomain,omitempty"`
	Items           []ClientMigrationPreviewItem `json:"items"`
	TotalItems      int                          `json:"totalItems" example:"2"`
	Truncated       bool                         `json:"truncated" example:"false"`
}

type ClientMigrationApplyResponse struct {
	Mode           string `json:"mode" example:"template"`
	Updated        int    `json:"updated" example:"2"`
	Cleared        int    `json:"cleared" example:"0"`
	Unchanged      int    `json:"unchanged" example:"0"`
	UnmatchedCount int    `json:"unmatchedCount" example:"0"`
}

type migrationUpdate struct {
	clientID int
	url      string
}

type migrationPlan struct {
	mode               string
	scope              string
	totalTargeted      int
	readyCount         int
	clearCount         int
	unchangedCount     int
	unmatchedCount     int
	invalidCount       int
	clientsWithoutSub  bool
	items              []ClientMigrationPreviewItem
	updates            []migrationUpdate
	firstInvalidReason string
}

// PreviewSubscriptionMigration validates and resolves a migration request without
// writing to the database.
func (s *ClientService) PreviewSubscriptionMigration(settingSvc *SettingService, req ClientMigrationRequest) (ClientMigrationPreviewResponse, error) {
	plan, err := buildMigrationPlan(database.GetDB(), req, false)
	if err != nil {
		return ClientMigrationPreviewResponse{}, err
	}

	resp := ClientMigrationPreviewResponse{
		Mode:           plan.mode,
		Scope:          plan.scope,
		TotalTargeted:  plan.totalTargeted,
		ReadyCount:     plan.readyCount,
		ClearCount:     plan.clearCount,
		UnchangedCount: plan.unchangedCount,
		UnmatchedCount: plan.unmatchedCount,
		InvalidCount:   plan.invalidCount,
		CanApply:       plan.invalidCount == 0 && (plan.readyCount > 0 || plan.clearCount > 0),
		TotalItems:     len(plan.items),
	}

	if settingSvc != nil {
		if subEnable, err := settingSvc.GetSubEnable(); err == nil && !subEnable {
			resp.Warnings = append(resp.Warnings, "sub_disabled")
		}
		if autoDetect, err := settingSvc.GetSubHappAutoDetect(); err == nil && !autoDetect {
			resp.Warnings = append(resp.Warnings, "happ_autodetect_disabled")
		}
		globalNewURL, _ := settingSvc.GetSubHappNewUrl()
		globalNewDomain, _ := settingSvc.GetSubHappNewDomain()
		resp.GlobalNewURL = strings.TrimSpace(globalNewURL)
		resp.GlobalNewDomain = strings.TrimSpace(globalNewDomain)
		if resp.GlobalNewURL != "" || resp.GlobalNewDomain != "" {
			if plan.mode == ClientMigrationModeClear {
				resp.Warnings = append(resp.Warnings, "falls_back_to_global_migration")
			} else {
				resp.Warnings = append(resp.Warnings, "overrides_global_migration")
			}
		}
	}
	if plan.clientsWithoutSub && plan.mode != ClientMigrationModeClear {
		resp.Warnings = append(resp.Warnings, "clients_without_sub_id")
	}

	ordered := prioritizePreviewItems(plan.items)
	if len(ordered) > maxMigrationPreviewItems {
		resp.Items = ordered[:maxMigrationPreviewItems]
		resp.Truncated = true
	} else {
		resp.Items = ordered
	}
	if resp.Items == nil {
		resp.Items = []ClientMigrationPreviewItem{}
	}
	return resp, nil
}

// ApplySubscriptionMigration atomically updates per-client Happ New-Url overrides
// without modifying Sub IDs, inbound configs, or requiring an Xray restart.
func (s *ClientService) ApplySubscriptionMigration(req ClientMigrationRequest) (ClientMigrationApplyResponse, error) {
	var res ClientMigrationApplyResponse
	err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		plan, err := buildMigrationPlan(tx, req, true)
		if err != nil {
			return err
		}
		if plan.invalidCount > 0 {
			return common.NewErrorf("migration validation failed for %d item(s): %s", plan.invalidCount, plan.firstInvalidReason)
		}
		if plan.totalTargeted == 0 {
			return common.NewError("no matching clients found")
		}

		if err := applyMigrationUpdatesTx(tx, plan.mode, plan.updates); err != nil {
			return err
		}
		res = ClientMigrationApplyResponse{
			Mode:           plan.mode,
			Updated:        plan.readyCount,
			Cleared:        plan.clearCount,
			Unchanged:      plan.unchangedCount,
			UnmatchedCount: plan.unmatchedCount,
		}
		return nil
	})
	if err != nil {
		return ClientMigrationApplyResponse{}, err
	}
	return res, nil
}

func applyMigrationUpdatesTx(tx *gorm.DB, mode string, updates []migrationUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	if mode == ClientMigrationModeClear || mode == ClientMigrationModeTemplate {
		targetURL := updates[0].url
		ids := make([]int, len(updates))
		for i, u := range updates {
			ids[i] = u.clientID
		}
		for _, batch := range chunkInts(ids, sqlInChunk) {
			if err := tx.Model(&model.ClientRecord{}).
				Where("id IN ?", batch).
				Update("sub_migration_url", targetURL).Error; err != nil {
				return err
			}
		}
		return nil
	}
	for _, u := range updates {
		if err := tx.Model(&model.ClientRecord{}).
			Where("id = ?", u.clientID).
			Update("sub_migration_url", u.url).Error; err != nil {
			return err
		}
	}
	return nil
}

func buildMigrationPlan(tx *gorm.DB, req ClientMigrationRequest, lockRows bool) (*migrationPlan, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case ClientMigrationModeTemplate:
		return buildTemplateMigrationPlan(tx, req, lockRows)
	case ClientMigrationModeClear:
		return buildClearMigrationPlan(tx, req, lockRows)
	case ClientMigrationModeMapping:
		return buildMappingMigrationPlan(tx, req, lockRows)
	default:
		return nil, common.NewError("invalid migration mode")
	}
}

func loadScopedMigrationClients(tx *gorm.DB, scope string, emails []string, lockRows bool) (string, []model.ClientRecord, []string, error) {
	normScope := strings.ToLower(strings.TrimSpace(scope))
	if normScope == "" {
		if len(emails) > 0 {
			normScope = ClientMigrationScopeSelected
		} else {
			normScope = ClientMigrationScopeAll
		}
	}
	query := tx.Model(&model.ClientRecord{}).Order("id ASC")
	if lockRows {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	switch normScope {
	case ClientMigrationScopeAll:
		var records []model.ClientRecord
		if err := query.Find(&records).Error; err != nil {
			return "", nil, nil, err
		}
		return normScope, records, nil, nil
	case ClientMigrationScopeSelected:
		cleanEmails := trimmedUniqueEmails(emails)
		if len(cleanEmails) == 0 {
			return "", nil, nil, common.NewError("at least one client must be selected")
		}
		if len(cleanEmails) > maxMigrationEntries {
			return "", nil, nil, common.NewErrorf("too many clients selected (max %d)", maxMigrationEntries)
		}
		byEmail, err := clientRecordsByEmail(query, cleanEmails)
		if err != nil {
			return "", nil, nil, err
		}
		var records []model.ClientRecord
		var missing []string
		for _, email := range cleanEmails {
			if rec := byEmail[email]; rec != nil {
				records = append(records, *rec)
			} else {
				missing = append(missing, email)
			}
		}
		sort.Slice(records, func(i, j int) bool { return records[i].Id < records[j].Id })
		return normScope, records, missing, nil
	default:
		return "", nil, nil, common.NewError("invalid migration scope")
	}
}

func buildTemplateMigrationPlan(tx *gorm.DB, req ClientMigrationRequest, lockRows bool) (*migrationPlan, error) {
	normalizedURL, err := common.ValidateHappMigrationURLTemplate(req.URL)
	if err != nil {
		return nil, common.NewError("invalid migration URL:", err.Error())
	}
	if normalizedURL == "" {
		return nil, common.NewError("migration URL is required")
	}
	scope, records, missing, err := loadScopedMigrationClients(tx, req.Scope, req.Emails, lockRows)
	if err != nil {
		return nil, err
	}
	plan := &migrationPlan{
		mode:          ClientMigrationModeTemplate,
		scope:         scope,
		totalTargeted: len(records),
		items:         make([]ClientMigrationPreviewItem, 0, len(records)+len(missing)),
	}
	for _, email := range missing {
		plan.unmatchedCount++
		plan.items = append(plan.items, ClientMigrationPreviewItem{
			Email:  email,
			Status: ClientMigrationStatusUnmatched,
			Reason: "client not found",
		})
	}
	for _, rec := range records {
		if strings.TrimSpace(rec.SubID) == "" {
			plan.clientsWithoutSub = true
		}
		resolved, renderErr := renderClientMigrationURL(normalizedURL, rec)
		if renderErr != nil {
			plan.invalidCount++
			if plan.firstInvalidReason == "" {
				plan.firstInvalidReason = fmt.Sprintf("%s: %v", rec.Email, renderErr)
			}
			plan.items = append(plan.items, ClientMigrationPreviewItem{
				Email:      rec.Email,
				SubID:      rec.SubID,
				CurrentURL: rec.SubMigrationUrl,
				TargetURL:  normalizedURL,
				Status:     ClientMigrationStatusInvalid,
				Reason:     renderErr.Error(),
			})
			continue
		}
		if rec.SubMigrationUrl == normalizedURL {
			plan.unchangedCount++
			plan.items = append(plan.items, ClientMigrationPreviewItem{
				Email:       rec.Email,
				SubID:       rec.SubID,
				CurrentURL:  rec.SubMigrationUrl,
				TargetURL:   normalizedURL,
				ResolvedURL: resolved,
				Status:      ClientMigrationStatusUnchanged,
			})
			continue
		}
		plan.readyCount++
		plan.updates = append(plan.updates, migrationUpdate{clientID: rec.Id, url: normalizedURL})
		plan.items = append(plan.items, ClientMigrationPreviewItem{
			Email:       rec.Email,
			SubID:       rec.SubID,
			CurrentURL:  rec.SubMigrationUrl,
			TargetURL:   normalizedURL,
			ResolvedURL: resolved,
			Status:      ClientMigrationStatusReady,
		})
	}
	return plan, nil
}

func buildClearMigrationPlan(tx *gorm.DB, req ClientMigrationRequest, lockRows bool) (*migrationPlan, error) {
	scope, records, missing, err := loadScopedMigrationClients(tx, req.Scope, req.Emails, lockRows)
	if err != nil {
		return nil, err
	}
	plan := &migrationPlan{
		mode:          ClientMigrationModeClear,
		scope:         scope,
		totalTargeted: len(records),
		items:         make([]ClientMigrationPreviewItem, 0, len(records)+len(missing)),
	}
	for _, email := range missing {
		plan.unmatchedCount++
		plan.items = append(plan.items, ClientMigrationPreviewItem{
			Email:  email,
			Status: ClientMigrationStatusUnmatched,
			Reason: "client not found",
		})
	}
	for _, rec := range records {
		if rec.SubMigrationUrl == "" {
			plan.unchangedCount++
			plan.items = append(plan.items, ClientMigrationPreviewItem{
				Email:      rec.Email,
				SubID:      rec.SubID,
				CurrentURL: "",
				Status:     ClientMigrationStatusUnchanged,
			})
			continue
		}
		plan.clearCount++
		plan.updates = append(plan.updates, migrationUpdate{clientID: rec.Id, url: ""})
		plan.items = append(plan.items, ClientMigrationPreviewItem{
			Email:      rec.Email,
			SubID:      rec.SubID,
			CurrentURL: rec.SubMigrationUrl,
			Status:     ClientMigrationStatusClear,
		})
	}
	return plan, nil
}

func buildMappingMigrationPlan(tx *gorm.DB, req ClientMigrationRequest, lockRows bool) (*migrationPlan, error) {
	entries, err := resolveMigrationMappingEntries(req)
	if err != nil {
		return nil, err
	}
	subIDs := make([]string, len(entries))
	for i, e := range entries {
		subIDs[i] = e.SubID
	}
	bySubID, err := clientRecordsBySubID(tx, subIDs, lockRows)
	if err != nil {
		return nil, err
	}

	plan := &migrationPlan{
		mode:  ClientMigrationModeMapping,
		items: make([]ClientMigrationPreviewItem, 0, len(entries)),
	}
	for _, entry := range entries {
		normalizedURL, valErr := common.ValidateHappMigrationURLTemplate(entry.URL)
		if valErr == nil && normalizedURL == "" {
			valErr = errors.New("migration URL is required")
		}
		matched := bySubID[entry.SubID]
		if len(matched) == 0 {
			if valErr != nil {
				plan.invalidCount++
				if plan.firstInvalidReason == "" {
					plan.firstInvalidReason = fmt.Sprintf("%s: %v", entry.SubID, valErr)
				}
				plan.items = append(plan.items, ClientMigrationPreviewItem{
					SubID:     entry.SubID,
					TargetURL: entry.URL,
					Status:    ClientMigrationStatusInvalid,
					Reason:    valErr.Error(),
				})
				continue
			}
			plan.unmatchedCount++
			plan.items = append(plan.items, ClientMigrationPreviewItem{
				SubID:     entry.SubID,
				TargetURL: normalizedURL,
				Status:    ClientMigrationStatusUnmatched,
				Reason:    "no client with matching Sub ID",
			})
			continue
		}
		for _, rec := range matched {
			plan.totalTargeted++
			if valErr != nil {
				plan.invalidCount++
				if plan.firstInvalidReason == "" {
					plan.firstInvalidReason = fmt.Sprintf("%s: %v", rec.Email, valErr)
				}
				plan.items = append(plan.items, ClientMigrationPreviewItem{
					Email:      rec.Email,
					SubID:      rec.SubID,
					CurrentURL: rec.SubMigrationUrl,
					TargetURL:  entry.URL,
					Status:     ClientMigrationStatusInvalid,
					Reason:     valErr.Error(),
				})
				continue
			}
			resolved, renderErr := renderClientMigrationURL(normalizedURL, rec)
			if renderErr != nil {
				plan.invalidCount++
				if plan.firstInvalidReason == "" {
					plan.firstInvalidReason = fmt.Sprintf("%s: %v", rec.Email, renderErr)
				}
				plan.items = append(plan.items, ClientMigrationPreviewItem{
					Email:      rec.Email,
					SubID:      rec.SubID,
					CurrentURL: rec.SubMigrationUrl,
					TargetURL:  normalizedURL,
					Status:     ClientMigrationStatusInvalid,
					Reason:     renderErr.Error(),
				})
				continue
			}
			if rec.SubMigrationUrl == normalizedURL {
				plan.unchangedCount++
				plan.items = append(plan.items, ClientMigrationPreviewItem{
					Email:       rec.Email,
					SubID:       rec.SubID,
					CurrentURL:  rec.SubMigrationUrl,
					TargetURL:   normalizedURL,
					ResolvedURL: resolved,
					Status:      ClientMigrationStatusUnchanged,
				})
				continue
			}
			plan.readyCount++
			plan.updates = append(plan.updates, migrationUpdate{clientID: rec.Id, url: normalizedURL})
			plan.items = append(plan.items, ClientMigrationPreviewItem{
				Email:       rec.Email,
				SubID:       rec.SubID,
				CurrentURL:  rec.SubMigrationUrl,
				TargetURL:   normalizedURL,
				ResolvedURL: resolved,
				Status:      ClientMigrationStatusReady,
			})
		}
	}
	return plan, nil
}

func clientRecordsBySubID(tx *gorm.DB, subIDs []string, lockRows bool) (map[string][]model.ClientRecord, error) {
	bySubID := make(map[string][]model.ClientRecord, len(subIDs))
	if len(subIDs) == 0 {
		return bySubID, nil
	}
	sorted := append([]string(nil), subIDs...)
	sort.Strings(sorted)
	for _, batch := range chunkStrings(sorted, sqlInChunk) {
		q := tx.Model(&model.ClientRecord{}).Where("sub_id IN ?", batch).Order("id ASC")
		if lockRows {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var rows []model.ClientRecord
		if err := q.Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			bySubID[r.SubID] = append(bySubID[r.SubID], r)
		}
	}
	return bySubID, nil
}

func renderClientMigrationURL(template string, rec model.ClientRecord) (string, error) {
	return common.RenderHappMigrationURL(template, func(token string) string {
		switch token {
		case "EMAIL":
			return rec.Email
		case "ID":
			return rec.UUID
		case "SHORT_ID":
			if len(rec.UUID) >= 8 {
				return rec.UUID[:8]
			}
			return rec.UUID
		case "TELEGRAM_ID":
			if rec.TgID != 0 {
				return strconv.FormatInt(rec.TgID, 10)
			}
			return ""
		case "SUB_ID":
			return rec.SubID
		default:
			return ""
		}
	})
}

func resolveMigrationMappingEntries(req ClientMigrationRequest) ([]ClientMigrationMappingEntry, error) {
	rawEntries := req.Entries
	if len(rawEntries) == 0 && strings.TrimSpace(req.ImportData) != "" {
		parsed, err := parseMigrationMappingImport(req.ImportData, req.ImportFormat)
		if err != nil {
			return nil, err
		}
		rawEntries = parsed
	}
	if len(rawEntries) == 0 {
		return nil, common.NewError("at least one Sub ID to URL mapping is required")
	}
	if len(rawEntries) > maxMigrationEntries {
		return nil, common.NewErrorf("too many mapping entries (max %d)", maxMigrationEntries)
	}
	seen := make(map[string]string, len(rawEntries))
	out := make([]ClientMigrationMappingEntry, 0, len(rawEntries))
	for i, e := range rawEntries {
		subID := strings.TrimSpace(e.SubID)
		if subID == "" {
			return nil, common.NewErrorf("mapping row %d is missing Sub ID", i+1)
		}
		urlVal := strings.TrimSpace(e.URL)
		if prev, exists := seen[subID]; exists {
			if prev != urlVal {
				return nil, common.NewErrorf("duplicate conflicting mapping for Sub ID %q", subID)
			}
			continue
		}
		seen[subID] = urlVal
		out = append(out, ClientMigrationMappingEntry{SubID: subID, URL: urlVal})
	}
	return out, nil
}

func parseMigrationMappingImport(raw, format string) ([]ClientMigrationMappingEntry, error) {
	cleaned := strings.TrimPrefix(raw, "\uFEFF")
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return nil, common.NewError("import data is empty")
	}
	kind := strings.ToLower(strings.TrimSpace(format))
	if kind == "" || kind == "auto" {
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			kind = "json"
		} else {
			kind = "csv"
		}
	}
	switch kind {
	case "json":
		return parseMigrationJSON(trimmed)
	case "csv":
		return parseMigrationCSV(trimmed)
	default:
		return nil, common.NewError("unsupported import format (expected csv or json)")
	}
}

func parseMigrationJSON(raw string) ([]ClientMigrationMappingEntry, error) {
	if strings.HasPrefix(raw, "{") {
		dec := json.NewDecoder(strings.NewReader(raw))
		tok, err := dec.Token()
		if err != nil || tok != json.Delim('{') {
			return nil, common.NewError("invalid JSON object mapping")
		}
		var out []ClientMigrationMappingEntry
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return nil, common.NewError("invalid JSON object mapping:", err.Error())
			}
			key, ok := kTok.(string)
			if !ok {
				return nil, common.NewError("invalid JSON object mapping key")
			}
			var val string
			if err := dec.Decode(&val); err != nil {
				return nil, common.NewError("invalid JSON object mapping value:", err.Error())
			}
			out = append(out, ClientMigrationMappingEntry{SubID: key, URL: val})
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
			return nil, common.NewError("invalid JSON object mapping")
		}
		if err := ensureJSONEOF(dec); err != nil {
			return nil, err
		}
		return out, nil
	}
	var rows []map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	if err := dec.Decode(&rows); err != nil {
		return nil, common.NewError("invalid JSON array mapping:", err.Error())
	}
	if err := ensureJSONEOF(dec); err != nil {
		return nil, err
	}
	out := make([]ClientMigrationMappingEntry, 0, len(rows))
	for i, row := range rows {
		subID, ok := firstStringField(row, "subId", "sub_id", "subid", "oldSubId", "old_sub_id", "from")
		if !ok {
			return nil, common.NewErrorf("JSON entry %d is missing subId", i+1)
		}
		urlVal, _ := firstStringField(row, "url", "newUrl", "new_url", "new-url", "migrationUrl", "migration_url", "subscriptionUrl", "subscription_url", "to")
		out = append(out, ClientMigrationMappingEntry{SubID: subID, URL: urlVal})
	}
	return out, nil
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return common.NewError("unexpected trailing JSON data")
	}
	return nil
}

func firstStringField(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, exists := m[k]; exists {
			if s, ok := v.(string); ok {
				return s, true
			}
		}
	}
	return "", false
}

func parseMigrationCSV(raw string) ([]ClientMigrationMappingEntry, error) {
	delimiter := detectCSVDelimiter(raw)
	reader := csv.NewReader(bytes.NewBufferString(raw))
	reader.Comma = delimiter
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = true

	var out []ClientMigrationMappingEntry
	subCol, urlCol := 0, 1
	headerChecked := false
	lineNum := 0

	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, common.NewError("invalid CSV mapping:", err.Error())
		}
		lineNum++
		if isBlankCSVRecord(record) {
			continue
		}
		if !headerChecked {
			headerChecked = true
			if sIdx, uIdx, isHeader := matchCSVHeader(record); isHeader {
				subCol, urlCol = sIdx, uIdx
				continue
			}
		}
		if len(record) <= max(subCol, urlCol) {
			return nil, common.NewErrorf("CSV row %d must contain at least 2 columns (subId, url)", lineNum)
		}
		out = append(out, ClientMigrationMappingEntry{
			SubID: strings.TrimSpace(record[subCol]),
			URL:   strings.TrimSpace(record[urlCol]),
		})
	}
	return out, nil
}

func detectCSVDelimiter(raw string) rune {
	firstLine := raw
	if idx := strings.IndexAny(raw, "\r\n"); idx >= 0 {
		firstLine = raw[:idx]
	}
	if strings.Count(firstLine, ",") == 0 {
		if strings.Count(firstLine, ";") > 0 {
			return ';'
		}
		if strings.Count(firstLine, "\t") > 0 {
			return '\t'
		}
	}
	return ','
}

func isBlankCSVRecord(record []string) bool {
	for _, f := range record {
		if strings.TrimSpace(f) != "" {
			return false
		}
	}
	return true
}

func matchCSVHeader(record []string) (int, int, bool) {
	subIdx, urlIdx := -1, -1
	for i, col := range record {
		key := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(col, "\uFEFF")))
		switch key {
		case "subid", "sub_id", "sub-id", "old_sub_id", "oldsubid", "old-sub-id", "from":
			if subIdx < 0 {
				subIdx = i
			}
		case "url", "newurl", "new_url", "new-url", "migration_url", "migrationurl", "subscription_url", "subscriptionurl", "to":
			if urlIdx < 0 {
				urlIdx = i
			}
		}
	}
	return subIdx, urlIdx, subIdx >= 0 && urlIdx >= 0
}

func prioritizePreviewItems(items []ClientMigrationPreviewItem) []ClientMigrationPreviewItem {
	rank := func(status string) int {
		switch status {
		case ClientMigrationStatusInvalid:
			return 0
		case ClientMigrationStatusUnmatched:
			return 1
		case ClientMigrationStatusReady, ClientMigrationStatusClear:
			return 2
		default:
			return 3
		}
	}
	ordered := append([]ClientMigrationPreviewItem(nil), items...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return rank(ordered[i].Status) < rank(ordered[j].Status)
	})
	return ordered
}
