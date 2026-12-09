package service

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/csv"
	"encoding/hex"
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

	maxMigrationEntries       = 50000
	maxMigrationPreviewItems  = 200
	maxDuplicateURLSampleSize = 20

	// Schema-scoped PostgreSQL advisory lock key ("XCMG") serializing concurrent Apply calls.
	clientMigrationAdvisoryLockKey = 0x58434d47
)

type ClientMigrationMappingEntry struct {
	SubID string `json:"subId" example:"abcd1234"`
	URL   string `json:"url" example:"https://remna.example.com/api/sub/token"`
}

type ClientMigrationRequest struct {
	Mode               string                        `json:"mode" example:"template"`
	Scope              string                        `json:"scope,omitempty" example:"selected"`
	Emails             []string                      `json:"emails,omitempty" example:"[\"alice@example.com\"]"`
	URL                string                        `json:"url,omitempty" example:"https://new.example.com/sub/{{SUB_ID}}"`
	Entries            []ClientMigrationMappingEntry `json:"entries,omitempty"`
	ImportData         string                        `json:"importData,omitempty"`
	ImportFormat       string                        `json:"importFormat,omitempty" example:"auto"`
	PreviewToken       string                        `json:"previewToken,omitempty"`
	AllowDuplicateURLs bool                          `json:"allowDuplicateUrls,omitempty"`
}

type ClientMigrationPreviewItem struct {
	Email        string `json:"email,omitempty" example:"alice@example.com"`
	SubID        string `json:"subId,omitempty" example:"abcd1234"`
	CurrentURL   string `json:"currentUrl,omitempty"`
	TargetURL    string `json:"targetUrl,omitempty"`
	ResolvedURL  string `json:"resolvedUrl,omitempty"`
	Status       string `json:"status" example:"ready"`
	Reason       string `json:"reason,omitempty"`
	DuplicateURL bool   `json:"duplicateUrl,omitempty"`
	SharedSubID  bool   `json:"sharedSubId,omitempty"`
}

type ClientMigrationPreviewResponse struct {
	Mode              string                       `json:"mode" example:"template"`
	Scope             string                       `json:"scope,omitempty" example:"selected"`
	PreviewToken      string                       `json:"previewToken,omitempty"`
	TotalTargeted     int                          `json:"totalTargeted" example:"2"`
	ReadyCount        int                          `json:"readyCount" example:"2"`
	ClearCount        int                          `json:"clearCount" example:"0"`
	UnchangedCount    int                          `json:"unchangedCount" example:"0"`
	UnmatchedCount    int                          `json:"unmatchedCount" example:"0"`
	InvalidCount      int                          `json:"invalidCount" example:"0"`
	DuplicateURLCount int                          `json:"duplicateUrlCount" example:"0"`
	DuplicateURLs     []string                     `json:"duplicateUrls,omitempty"`
	CanApply          bool                         `json:"canApply" example:"true"`
	Warnings          []string                     `json:"warnings,omitempty"`
	GlobalNewURL      string                       `json:"globalNewUrl,omitempty"`
	GlobalNewDomain   string                       `json:"globalNewDomain,omitempty"`
	Items             []ClientMigrationPreviewItem `json:"items"`
	TotalItems        int                          `json:"totalItems" example:"2"`
	Truncated         bool                         `json:"truncated" example:"false"`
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

type migrationPlanItem struct {
	clientID int
	item     ClientMigrationPreviewItem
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
	duplicateURLCount  int
	duplicateURLs      []string
	clientsWithoutSub  bool
	hasSharedSubID     bool
	items              []migrationPlanItem
	updates            []migrationUpdate
	firstInvalidReason string
}

// PreviewSubscriptionMigration validates and resolves a migration request without
// writing to the database, returning a confirmation token bound to the exact plan.
func (s *ClientService) PreviewSubscriptionMigration(settingSvc *SettingService, req ClientMigrationRequest) (ClientMigrationPreviewResponse, error) {
	plan, err := buildMigrationPlan(database.GetDB(), req, false)
	if err != nil {
		return ClientMigrationPreviewResponse{}, err
	}

	canApply := plan.invalidCount == 0 &&
		(plan.duplicateURLCount == 0 || req.AllowDuplicateURLs) &&
		(plan.readyCount > 0 || plan.clearCount > 0)

	resp := ClientMigrationPreviewResponse{
		Mode:              plan.mode,
		Scope:             plan.scope,
		TotalTargeted:     plan.totalTargeted,
		ReadyCount:        plan.readyCount,
		ClearCount:        plan.clearCount,
		UnchangedCount:    plan.unchangedCount,
		UnmatchedCount:    plan.unmatchedCount,
		InvalidCount:      plan.invalidCount,
		DuplicateURLCount: plan.duplicateURLCount,
		DuplicateURLs:     plan.duplicateURLs,
		CanApply:          canApply,
		TotalItems:        len(plan.items),
	}
	if canApply {
		resp.PreviewToken = computeMigrationPreviewToken(plan, req.AllowDuplicateURLs)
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
	if plan.hasSharedSubID {
		resp.Warnings = append(resp.Warnings, "shared_sub_id_clients")
	}
	if plan.duplicateURLCount > 0 {
		resp.Warnings = append(resp.Warnings, "duplicate_resolved_urls")
	}

	rawItems := make([]ClientMigrationPreviewItem, len(plan.items))
	for i := range plan.items {
		rawItems[i] = plan.items[i].item
	}
	ordered := prioritizePreviewItems(rawItems)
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
// after verifying the confirmed preview token against locked database rows.
func (s *ClientService) ApplySubscriptionMigration(req ClientMigrationRequest) (ClientMigrationApplyResponse, error) {
	expectedToken := strings.TrimSpace(req.PreviewToken)
	if expectedToken == "" {
		return ClientMigrationApplyResponse{}, common.NewError("preview confirmation token is required; run preview first")
	}

	var res ClientMigrationApplyResponse
	err := runSerializedTx(func(tx *gorm.DB) error {
		return applySubscriptionMigrationTx(tx, req, expectedToken, &res)
	})
	if err != nil {
		return ClientMigrationApplyResponse{}, err
	}
	return res, nil
}

func applySubscriptionMigrationTx(tx *gorm.DB, req ClientMigrationRequest, expectedToken string, res *ClientMigrationApplyResponse) error {
	if tx.Name() == database.DialectPostgres {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?, hashtext(current_schema()))", clientMigrationAdvisoryLockKey).Error; err != nil {
			return err
		}
	}
	plan, err := buildMigrationPlan(tx, req, true)
	if err != nil {
		return err
	}
	if plan.invalidCount > 0 {
		return common.NewErrorf("migration validation failed for %d item(s): %s", plan.invalidCount, plan.firstInvalidReason)
	}
	if plan.duplicateURLCount > 0 && !req.AllowDuplicateURLs {
		return common.NewErrorf("duplicate resolved URL detected across %d client item(s); review preview or confirm allowDuplicateUrls", plan.duplicateURLCount)
	}
	if plan.totalTargeted == 0 || (plan.readyCount == 0 && plan.clearCount == 0) {
		return common.NewError("migration preview is stale or has no pending changes; run preview again")
	}

	actualToken := computeMigrationPreviewToken(plan, req.AllowDuplicateURLs)
	if subtle.ConstantTimeCompare([]byte(actualToken), []byte(expectedToken)) != 1 {
		return common.NewError("migration preview is stale or no longer matches current clients; run preview again")
	}

	if err := applyMigrationUpdatesTx(tx, plan.mode, plan.updates); err != nil {
		return err
	}
	*res = ClientMigrationApplyResponse{
		Mode:           plan.mode,
		Updated:        plan.readyCount,
		Cleared:        plan.clearCount,
		Unchanged:      plan.unchangedCount,
		UnmatchedCount: plan.unmatchedCount,
	}
	return nil
}

func computeMigrationPreviewToken(plan *migrationPlan, allowDuplicateURLs bool) string {
	sorted := append([]migrationPlanItem(nil), plan.items...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.clientID != b.clientID {
			return a.clientID < b.clientID
		}
		if a.item.Email != b.item.Email {
			return a.item.Email < b.item.Email
		}
		if a.item.SubID != b.item.SubID {
			return a.item.SubID < b.item.SubID
		}
		if a.item.Status != b.item.Status {
			return a.item.Status < b.item.Status
		}
		return a.item.TargetURL < b.item.TargetURL
	})

	h := sha256.New()
	writeField := func(v string) {
		_, _ = fmt.Fprintf(h, "%d:%s\n", len(v), v)
	}
	writeField("v1")
	writeField(plan.mode)
	writeField(plan.scope)
	writeField(strconv.FormatBool(allowDuplicateURLs))
	writeField(strconv.Itoa(plan.totalTargeted))
	writeField(strconv.Itoa(plan.readyCount))
	writeField(strconv.Itoa(plan.clearCount))
	writeField(strconv.Itoa(plan.unchangedCount))
	writeField(strconv.Itoa(plan.unmatchedCount))
	writeField(strconv.Itoa(plan.invalidCount))
	writeField(strconv.Itoa(plan.duplicateURLCount))
	for _, entry := range sorted {
		writeField(strconv.Itoa(entry.clientID))
		writeField(entry.item.Email)
		writeField(entry.item.SubID)
		writeField(entry.item.CurrentURL)
		writeField(entry.item.TargetURL)
		writeField(entry.item.ResolvedURL)
		writeField(entry.item.Status)
		writeField(entry.item.Reason)
		writeField(strconv.FormatBool(entry.item.DuplicateURL))
		writeField(strconv.FormatBool(entry.item.SharedSubID))
	}
	return hex.EncodeToString(h.Sum(nil))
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
		if strings.TrimSpace(req.Scope) != "" || len(req.Emails) > 0 {
			return nil, common.NewError("scope and emails cannot be set in mapping mode")
		}
		return buildMappingMigrationPlan(tx, req, lockRows)
	default:
		return nil, common.NewError("invalid migration mode")
	}
}

type scopedClientsResult struct {
	scope            string
	records          []model.ClientRecord
	missing          []string
	canonicalBySubID map[string]model.ClientRecord
	sharedSubIDs     map[string]bool
}

func loadScopedMigrationClients(tx *gorm.DB, scope string, emails []string, lockRows bool) (scopedClientsResult, error) {
	normScope := strings.ToLower(strings.TrimSpace(scope))
	if normScope == "" {
		return scopedClientsResult{}, common.NewError("migration scope is required (must be 'selected' or 'all')")
	}
	query := tx.Model(&model.ClientRecord{}).Order("id ASC")
	if lockRows {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}

	switch normScope {
	case ClientMigrationScopeAll:
		if len(emails) > 0 {
			return scopedClientsResult{}, common.NewError("cannot specify emails when scope is 'all'")
		}
		var records []model.ClientRecord
		if err := query.Find(&records).Error; err != nil {
			return scopedClientsResult{}, err
		}
		canonical, shared := indexCanonicalSubIDs(records)
		return scopedClientsResult{
			scope:            normScope,
			records:          records,
			canonicalBySubID: canonical,
			sharedSubIDs:     shared,
		}, nil

	case ClientMigrationScopeSelected:
		cleanEmails := trimmedUniqueEmails(emails)
		if len(cleanEmails) == 0 {
			return scopedClientsResult{}, common.NewError("at least one client must be selected")
		}
		if len(cleanEmails) > maxMigrationEntries {
			return scopedClientsResult{}, common.NewErrorf("too many clients selected (max %d)", maxMigrationEntries)
		}
		byEmail, err := clientRecordsByEmail(query, cleanEmails)
		if err != nil {
			return scopedClientsResult{}, err
		}
		var selected []model.ClientRecord
		var missing []string
		subIDSet := make(map[string]struct{})
		for _, email := range cleanEmails {
			if rec := byEmail[email]; rec != nil {
				selected = append(selected, *rec)
				if rec.SubID != "" {
					subIDSet[rec.SubID] = struct{}{}
				}
			} else {
				missing = append(missing, email)
			}
		}

		// Expand shared Sub IDs so all records sharing one subscription endpoint stay consistent.
		recordsByID := make(map[int]model.ClientRecord, len(selected))
		for _, rec := range selected {
			recordsByID[rec.Id] = rec
		}
		if len(subIDSet) > 0 {
			subIDs := make([]string, 0, len(subIDSet))
			for subID := range subIDSet {
				subIDs = append(subIDs, subID)
			}
			siblingsBySubID, err := clientRecordsBySubID(tx, subIDs, lockRows)
			if err != nil {
				return scopedClientsResult{}, err
			}
			for _, siblings := range siblingsBySubID {
				for _, sib := range siblings {
					recordsByID[sib.Id] = sib
				}
			}
		}

		records := make([]model.ClientRecord, 0, len(recordsByID))
		for _, rec := range recordsByID {
			records = append(records, rec)
		}
		sort.Slice(records, func(i, j int) bool { return records[i].Id < records[j].Id })
		canonical, shared := indexCanonicalSubIDs(records)
		return scopedClientsResult{
			scope:            normScope,
			records:          records,
			missing:          missing,
			canonicalBySubID: canonical,
			sharedSubIDs:     shared,
		}, nil

	default:
		return scopedClientsResult{}, common.NewError("invalid migration scope (must be 'selected' or 'all')")
	}
}

func indexCanonicalSubIDs(records []model.ClientRecord) (map[string]model.ClientRecord, map[string]bool) {
	counts := make(map[string]int)
	canonical := make(map[string]model.ClientRecord)
	for _, rec := range records {
		if rec.SubID == "" {
			continue
		}
		counts[rec.SubID]++
		if prev, exists := canonical[rec.SubID]; !exists || rec.Id < prev.Id {
			canonical[rec.SubID] = rec
		}
	}
	shared := make(map[string]bool)
	for subID, n := range counts {
		if n > 1 {
			shared[subID] = true
		}
	}
	return canonical, shared
}

func buildTemplateMigrationPlan(tx *gorm.DB, req ClientMigrationRequest, lockRows bool) (*migrationPlan, error) {
	normalizedURL, err := common.ValidateHappMigrationURLTemplate(req.URL)
	if err != nil {
		return nil, common.NewError("invalid migration URL:", err.Error())
	}
	if normalizedURL == "" {
		return nil, common.NewError("migration URL is required")
	}
	scoped, err := loadScopedMigrationClients(tx, req.Scope, req.Emails, lockRows)
	if err != nil {
		return nil, err
	}
	plan := &migrationPlan{
		mode:           ClientMigrationModeTemplate,
		scope:          scoped.scope,
		totalTargeted:  len(scoped.records),
		hasSharedSubID: len(scoped.sharedSubIDs) > 0,
		items:          make([]migrationPlanItem, 0, len(scoped.records)+len(scoped.missing)),
	}
	for _, email := range scoped.missing {
		plan.unmatchedCount++
		plan.items = append(plan.items, migrationPlanItem{
			item: ClientMigrationPreviewItem{
				Email:  email,
				Status: ClientMigrationStatusUnmatched,
				Reason: "client not found",
			},
		})
	}
	targetedIDs := make(map[int]bool, len(scoped.records))
	for _, rec := range scoped.records {
		targetedIDs[rec.Id] = true
		if strings.TrimSpace(rec.SubID) == "" {
			plan.clientsWithoutSub = true
		}
		shared := rec.SubID != "" && scoped.sharedSubIDs[rec.SubID]
		renderRec := rec
		if rec.SubID != "" {
			if canon, ok := scoped.canonicalBySubID[rec.SubID]; ok {
				renderRec = canon
			}
		}
		resolved, renderErr := renderClientMigrationURL(normalizedURL, renderRec)
		if renderErr != nil {
			plan.invalidCount++
			if plan.firstInvalidReason == "" {
				plan.firstInvalidReason = fmt.Sprintf("%s: %v", rec.Email, renderErr)
			}
			plan.items = append(plan.items, migrationPlanItem{
				clientID: rec.Id,
				item: ClientMigrationPreviewItem{
					Email:       rec.Email,
					SubID:       rec.SubID,
					CurrentURL:  rec.SubMigrationUrl,
					TargetURL:   normalizedURL,
					Status:      ClientMigrationStatusInvalid,
					Reason:      renderErr.Error(),
					SharedSubID: shared,
				},
			})
			continue
		}
		if rec.SubMigrationUrl == normalizedURL {
			plan.unchangedCount++
			plan.items = append(plan.items, migrationPlanItem{
				clientID: rec.Id,
				item: ClientMigrationPreviewItem{
					Email:       rec.Email,
					SubID:       rec.SubID,
					CurrentURL:  rec.SubMigrationUrl,
					TargetURL:   normalizedURL,
					ResolvedURL: resolved,
					Status:      ClientMigrationStatusUnchanged,
					SharedSubID: shared,
				},
			})
			continue
		}
		plan.readyCount++
		plan.updates = append(plan.updates, migrationUpdate{clientID: rec.Id, url: normalizedURL})
		plan.items = append(plan.items, migrationPlanItem{
			clientID: rec.Id,
			item: ClientMigrationPreviewItem{
				Email:       rec.Email,
				SubID:       rec.SubID,
				CurrentURL:  rec.SubMigrationUrl,
				TargetURL:   normalizedURL,
				ResolvedURL: resolved,
				Status:      ClientMigrationStatusReady,
				SharedSubID: shared,
			},
		})
	}
	if err := detectDuplicateResolvedURLs(tx, plan, targetedIDs); err != nil {
		return nil, err
	}
	return plan, nil
}

func buildClearMigrationPlan(tx *gorm.DB, req ClientMigrationRequest, lockRows bool) (*migrationPlan, error) {
	scoped, err := loadScopedMigrationClients(tx, req.Scope, req.Emails, lockRows)
	if err != nil {
		return nil, err
	}
	plan := &migrationPlan{
		mode:           ClientMigrationModeClear,
		scope:          scoped.scope,
		totalTargeted:  len(scoped.records),
		hasSharedSubID: len(scoped.sharedSubIDs) > 0,
		items:          make([]migrationPlanItem, 0, len(scoped.records)+len(scoped.missing)),
	}
	for _, email := range scoped.missing {
		plan.unmatchedCount++
		plan.items = append(plan.items, migrationPlanItem{
			item: ClientMigrationPreviewItem{
				Email:  email,
				Status: ClientMigrationStatusUnmatched,
				Reason: "client not found",
			},
		})
	}
	for _, rec := range scoped.records {
		shared := rec.SubID != "" && scoped.sharedSubIDs[rec.SubID]
		if rec.SubMigrationUrl == "" {
			plan.unchangedCount++
			plan.items = append(plan.items, migrationPlanItem{
				clientID: rec.Id,
				item: ClientMigrationPreviewItem{
					Email:       rec.Email,
					SubID:       rec.SubID,
					CurrentURL:  "",
					Status:      ClientMigrationStatusUnchanged,
					SharedSubID: shared,
				},
			})
			continue
		}
		plan.clearCount++
		plan.updates = append(plan.updates, migrationUpdate{clientID: rec.Id, url: ""})
		plan.items = append(plan.items, migrationPlanItem{
			clientID: rec.Id,
			item: ClientMigrationPreviewItem{
				Email:       rec.Email,
				SubID:       rec.SubID,
				CurrentURL:  rec.SubMigrationUrl,
				Status:      ClientMigrationStatusClear,
				SharedSubID: shared,
			},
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
		items: make([]migrationPlanItem, 0, len(entries)),
	}
	targetedIDs := make(map[int]bool)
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
				plan.items = append(plan.items, migrationPlanItem{
					item: ClientMigrationPreviewItem{
						SubID:     entry.SubID,
						TargetURL: entry.URL,
						Status:    ClientMigrationStatusInvalid,
						Reason:    valErr.Error(),
					},
				})
				continue
			}
			plan.unmatchedCount++
			plan.items = append(plan.items, migrationPlanItem{
				item: ClientMigrationPreviewItem{
					SubID:     entry.SubID,
					TargetURL: normalizedURL,
					Status:    ClientMigrationStatusUnmatched,
					Reason:    "no client with matching Sub ID",
				},
			})
			continue
		}
		shared := len(matched) > 1
		if shared {
			plan.hasSharedSubID = true
		}
		canonical := matched[0]
		for _, rec := range matched {
			plan.totalTargeted++
			targetedIDs[rec.Id] = true
			if valErr != nil {
				plan.invalidCount++
				if plan.firstInvalidReason == "" {
					plan.firstInvalidReason = fmt.Sprintf("%s: %v", rec.Email, valErr)
				}
				plan.items = append(plan.items, migrationPlanItem{
					clientID: rec.Id,
					item: ClientMigrationPreviewItem{
						Email:       rec.Email,
						SubID:       rec.SubID,
						CurrentURL:  rec.SubMigrationUrl,
						TargetURL:   entry.URL,
						Status:      ClientMigrationStatusInvalid,
						Reason:      valErr.Error(),
						SharedSubID: shared,
					},
				})
				continue
			}
			resolved, renderErr := renderClientMigrationURL(normalizedURL, canonical)
			if renderErr != nil {
				plan.invalidCount++
				if plan.firstInvalidReason == "" {
					plan.firstInvalidReason = fmt.Sprintf("%s: %v", rec.Email, renderErr)
				}
				plan.items = append(plan.items, migrationPlanItem{
					clientID: rec.Id,
					item: ClientMigrationPreviewItem{
						Email:       rec.Email,
						SubID:       rec.SubID,
						CurrentURL:  rec.SubMigrationUrl,
						TargetURL:   normalizedURL,
						Status:      ClientMigrationStatusInvalid,
						Reason:      renderErr.Error(),
						SharedSubID: shared,
					},
				})
				continue
			}
			if rec.SubMigrationUrl == normalizedURL {
				plan.unchangedCount++
				plan.items = append(plan.items, migrationPlanItem{
					clientID: rec.Id,
					item: ClientMigrationPreviewItem{
						Email:       rec.Email,
						SubID:       rec.SubID,
						CurrentURL:  rec.SubMigrationUrl,
						TargetURL:   normalizedURL,
						ResolvedURL: resolved,
						Status:      ClientMigrationStatusUnchanged,
						SharedSubID: shared,
					},
				})
				continue
			}
			plan.readyCount++
			plan.updates = append(plan.updates, migrationUpdate{clientID: rec.Id, url: normalizedURL})
			plan.items = append(plan.items, migrationPlanItem{
				clientID: rec.Id,
				item: ClientMigrationPreviewItem{
					Email:       rec.Email,
					SubID:       rec.SubID,
					CurrentURL:  rec.SubMigrationUrl,
					TargetURL:   normalizedURL,
					ResolvedURL: resolved,
					Status:      ClientMigrationStatusReady,
					SharedSubID: shared,
				},
			})
		}
	}
	if err := detectDuplicateResolvedURLs(tx, plan, targetedIDs); err != nil {
		return nil, err
	}
	return plan, nil
}

// ResolveSubMigrationState returns the canonical lowest-ID record for a Sub ID,
// its agreed override URL, and whether sibling rows carry conflicting overrides.
func ResolveSubMigrationState(rows []model.ClientRecord) (canonical model.ClientRecord, overrideURL string, conflict bool, ok bool) {
	if len(rows) == 0 {
		return model.ClientRecord{}, "", false, false
	}
	canonical = rows[0]
	for _, r := range rows {
		if r.Id < canonical.Id {
			canonical = r
		}
		override := strings.TrimSpace(r.SubMigrationUrl)
		if override == "" || conflict {
			continue
		}
		if overrideURL == "" {
			overrideURL = override
		} else if overrideURL != override {
			overrideURL = ""
			conflict = true
		}
	}
	return canonical, overrideURL, conflict, true
}

func subscriberKey(email, subID string) string {
	if s := strings.TrimSpace(subID); s != "" {
		return "sub:" + s
	}
	return "email:" + email
}

// detectDuplicateResolvedURLs checks whether distinct subscribers resolve to the
// same New-Url within the current batch or against already-migrated DB clients.
func detectDuplicateResolvedURLs(tx *gorm.DB, plan *migrationPlan, targetedIDs map[int]bool) error {
	urlSubscribers := make(map[string]map[string]struct{})
	addURL := func(resolvedURL, subKey string) {
		if resolvedURL == "" || subKey == "" {
			return
		}
		if urlSubscribers[resolvedURL] == nil {
			urlSubscribers[resolvedURL] = make(map[string]struct{})
		}
		urlSubscribers[resolvedURL][subKey] = struct{}{}
	}

	var existing []model.ClientRecord
	if err := tx.Model(&model.ClientRecord{}).
		Where("COALESCE(sub_migration_url, '') <> ''").
		Order("id ASC").
		Find(&existing).Error; err != nil {
		return err
	}
	nonTargetSubIDSet := make(map[string]struct{})
	var noSubIDRows []model.ClientRecord
	for _, rec := range existing {
		if targetedIDs[rec.Id] {
			continue
		}
		if rec.SubID != "" {
			nonTargetSubIDSet[rec.SubID] = struct{}{}
		} else {
			noSubIDRows = append(noSubIDRows, rec)
		}
	}
	if len(nonTargetSubIDSet) > 0 {
		subIDs := make([]string, 0, len(nonTargetSubIDSet))
		for subID := range nonTargetSubIDSet {
			subIDs = append(subIDs, subID)
		}
		// Load all rows for each Sub ID so canonical lowest-ID selection matches runtime.
		allBySubID, err := clientRecordsBySubID(tx, subIDs, false)
		if err != nil {
			return err
		}
		for subID, rows := range allBySubID {
			canon, overrideURL, conflict, ok := ResolveSubMigrationState(rows)
			if !ok || conflict || overrideURL == "" {
				continue
			}
			if resolved, err := renderClientMigrationURL(overrideURL, canon); err == nil && resolved != "" {
				addURL(resolved, subscriberKey(canon.Email, subID))
			}
		}
	}
	for _, rec := range noSubIDRows {
		if resolved, err := renderClientMigrationURL(rec.SubMigrationUrl, rec); err == nil && resolved != "" {
			addURL(resolved, subscriberKey(rec.Email, ""))
		}
	}

	for i := range plan.items {
		it := plan.items[i].item
		if it.Status != ClientMigrationStatusReady && it.Status != ClientMigrationStatusUnchanged {
			continue
		}
		addURL(it.ResolvedURL, subscriberKey(it.Email, it.SubID))
	}

	dupURLSet := make(map[string]struct{})
	for i := range plan.items {
		it := &plan.items[i].item
		if it.Status != ClientMigrationStatusReady && it.Status != ClientMigrationStatusUnchanged {
			continue
		}
		if len(urlSubscribers[it.ResolvedURL]) > 1 {
			it.DuplicateURL = true
			plan.duplicateURLCount++
			dupURLSet[it.ResolvedURL] = struct{}{}
		}
	}
	if len(dupURLSet) > 0 {
		urls := make([]string, 0, len(dupURLSet))
		for u := range dupURLSet {
			urls = append(urls, u)
		}
		sort.Strings(urls)
		if len(urls) > maxDuplicateURLSampleSize {
			urls = urls[:maxDuplicateURLSampleSize]
		}
		plan.duplicateURLs = urls
	}
	return nil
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
	rank := func(it ClientMigrationPreviewItem) int {
		if it.Status == ClientMigrationStatusInvalid {
			return 0
		}
		if it.DuplicateURL {
			return 1
		}
		if it.Status == ClientMigrationStatusUnmatched {
			return 2
		}
		if it.SharedSubID && (it.Status == ClientMigrationStatusReady || it.Status == ClientMigrationStatusClear) {
			return 3
		}
		if it.Status == ClientMigrationStatusReady || it.Status == ClientMigrationStatusClear {
			return 4
		}
		return 5
	}
	ordered := append([]ClientMigrationPreviewItem(nil), items...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return rank(ordered[i]) < rank(ordered[j])
	})
	return ordered
}
