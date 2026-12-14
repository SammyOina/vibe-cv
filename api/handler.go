// Copyright (c) Ultraviolet
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sammyoina/vibe-cv/internal/agent"
	"github.com/sammyoina/vibe-cv/internal/analytics"
	"github.com/sammyoina/vibe-cv/internal/batch"
	"github.com/sammyoina/vibe-cv/internal/db"
	"github.com/sammyoina/vibe-cv/internal/input"
	"github.com/sammyoina/vibe-cv/internal/latex"
	"github.com/sammyoina/vibe-cv/internal/llm"
	"github.com/sammyoina/vibe-cv/internal/parser"
	"github.com/sammyoina/vibe-cv/internal/types"
	"github.com/sammyoina/vibe-cv/pkg/auth"
)

// LatestHandler consolidates Phase 1-3 endpoints into /api/latest.
type LatestHandler struct {
	provider        llm.Provider
	repo            *db.Repository
	queue           *batch.JobQueue
	collector       *analytics.Collector
	authConfig      *auth.Config
	inputParser     *input.EnhancedParser
	cvParser        *parser.CVParser
	texGenerator    *latex.LaTeXGenerator
	outputDir       string
	atsHandler      *ATSHandler
	linkedinHandler *LinkedInHandler
	compilerAgent   *agent.CompilerAgent
}

// NewLatestHandler creates a new consolidated handler.
func NewLatestHandler(provider llm.Provider, repo *db.Repository, authConfig *auth.Config) *LatestHandler {
	outputDir := "./outputs"
	handler := &LatestHandler{
		provider:        provider,
		repo:            repo,
		queue:           batch.NewJobQueue(repo, 4), // 4 workers
		collector:       analytics.NewCollector(repo),
		authConfig:      authConfig,
		inputParser:     input.NewEnhancedParser(),
		cvParser:        parser.NewCVParser(),
		texGenerator:    latex.NewLaTeXGenerator(outputDir, "pdflatex"),
		outputDir:       outputDir,
		atsHandler:      NewATSHandler(provider, repo),
		linkedinHandler: NewLinkedInHandler(repo),
		compilerAgent:   agent.NewCompilerAgent(&agent.AgentConfig{Name: "Compiler"}, provider),
	}
	// Set the LLM provider on the batch queue
	handler.queue.SetProvider(provider)

	return handler
}

// StartQueue starts the batch job queue workers.
func (h *LatestHandler) StartQueue() {
	if h.queue != nil {
		h.queue.Start()
	}
}

// StopQueue stops the batch job queue workers.
func (h *LatestHandler) StopQueue() {
	if h.queue != nil {
		h.queue.Stop()
	}
}

// RegisterRoutes registers all latest API routes.
func (h *LatestHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/latest/customize-cv", h.CustomizeCV)
	mux.HandleFunc("POST /api/latest/batch-customize", h.BatchCustomize)
	mux.HandleFunc("GET /api/latest/versions/{cv_id}", h.GetVersions)
	mux.HandleFunc("GET /api/latest/versions/{version_id}/detail", h.GetVersionDetail)
	mux.HandleFunc("GET /api/latest/download/{version_id}", h.DownloadCV)
	mux.HandleFunc("POST /api/latest/compare-versions", h.CompareVersions)
	mux.HandleFunc("GET /api/latest/analytics", h.GetAnalytics)
	mux.HandleFunc("GET /api/latest/dashboard", h.GetDashboard)
	mux.HandleFunc("GET /api/latest/batch/{job_id}/status", h.GetBatchStatus)
	mux.HandleFunc("GET /api/latest/batch/{job_id}/download", h.DownloadBatch)
	mux.HandleFunc("GET /api/latest/health", h.Health)

	// ATS routes
	mux.HandleFunc("POST /api/latest/ats/analyze", h.atsHandler.AnalyzeCV)
	mux.HandleFunc("GET /api/latest/ats/{cv_version_id}", h.atsHandler.GetATSAnalysis)

	// LinkedIn routes
	mux.HandleFunc("POST /api/latest/linkedin/import", h.linkedinHandler.ImportLinkedIn)
	mux.HandleFunc("GET /api/latest/linkedin/imports", h.linkedinHandler.GetLinkedInImports)
	mux.HandleFunc("GET /api/latest/linkedin/{import_id}", h.linkedinHandler.GetLinkedInImport)

	// Template routes
	mux.HandleFunc("POST /api/latest/templates/render", h.RenderTemplate)
}

// CustomizeCV handles the main CV customization endpoint.
func (h *LatestHandler) CustomizeCV(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	var req types.CustomizeCVRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error": "invalid request"}`, http.StatusBadRequest)

		return
	}

	// Extract user if authenticated
	var identityID *int
	if user := auth.GetUser(r.Context()); user != nil {
		// Map Kratos user to database identity
		if user.KratosID != "" {
			identity, err := h.repo.GetOrCreateIdentity(user.KratosID, user.Email)
			if err != nil {
				// Log error but don't fail the request
				fmt.Printf("Failed to get/create identity: %v\n", err)
			} else {
				identityID = &identity.ID
			}
		}
	}

	// Get CV text (simplified - just use raw text for now)
	cvText := req.CV

	// Parse CV to database
	cvRecord, err := h.repo.CreateCV(identityID, cvText)
	if err != nil {
		http.Error(w, `{"error": "failed to store CV"}`, http.StatusInternalServerError)

		return
	}

	// Get job description
	jobDesc := req.JobDescription

	// Combine additional context strings
	contextStrings := make([]string, 0)
	for _, ctx := range req.AdditionalContext {
		if ctx.Type == "text" {
			contextStrings = append(contextStrings, ctx.Content)
		}
	}

	// Customize CV using LLM
	result, err := h.provider.Customize(r.Context(), cvText, jobDesc, contextStrings, req.LatexTemplate, req.IsFullLatex)
	if err != nil {
		http.Error(w, `{"error": "customization failed"}`, http.StatusInternalServerError)

		return
	}
	if result != nil {
		if cleaned, changed := llm.SanitizeUnsupportedCVFacts(cvText, result.ModifiedCV); changed {
			result.ModifiedCV = cleaned
			result.Modifications = append(result.Modifications, "Removed unsupported contact placeholders, relocated header locations, or inferred date ranges.")
		}
	}

	// Store version with features tracking
	resultJSON, _ := json.Marshal(result.Modifications)
	featuresUsed := json.RawMessage(`{"ats_optimization":false,"linkedin_import":false,"premium_llm":true}`)
	versionRecord, err := h.repo.CreateCVVersion(cvRecord.ID, jobDesc, result.ModifiedCV, &result.MatchScore, (*json.RawMessage)(&resultJSON), nil, &featuresUsed)
	if err != nil {
		fmt.Printf("Failed to store version: %v\n", err)
	}

	// Generate PDF with retry fallback logic
	pdfFilename := fmt.Sprintf("cv-%d", cvRecord.ID)
	finalLatex := result.ModifiedCV

	if req.IsFullLatex {
		// Attempt up to 3 times to fix LaTeX with the compiler agent
		maxRetries := 3
		for i := range maxRetries {
			_, err = h.texGenerator.GeneratePDF(finalLatex, pdfFilename, true)
			if err == nil {
				break // Success!
			}

			// If it's a compilation error, send it to the Compiler Agent
			if strings.Contains(err.Error(), "COMPILATION_ERROR") {
				fmt.Printf("LaTeX compilation failed (attempt %d). Invoking CompilerAgent...\n", i+1)
				state := &agent.AgentState{
					CurrentVersion:    finalLatex,
					CompilationError:  err.Error(),
					JobDescription:    jobDesc,
					AdditionalContext: contextStrings,
				}

				newState, agentErr := h.compilerAgent.Execute(r.Context(), state)
				if agentErr == nil && newState.FixedLaTeX != "" {
					finalLatex = newState.FixedLaTeX
					// Update the result so it gets saved to the database correctly
					result.ModifiedCV = finalLatex

					continue
				}
			}

			break
		}
	} else {
		_, err = h.texGenerator.GeneratePDF(finalLatex, pdfFilename, false)
	}

	// If we exhausted retries and it STILL failed, fallback to safe PDF
	if err != nil {
		fmt.Printf("Full LaTeX failed after retries. Falling back to safe PDF: %v\n", err)

		// Fallback: generate a safe PDF with raw text in a verbatim block
		// We use %% to escape the percent character for fmt.Sprintf
		safeLatex := fmt.Sprintf(`\documentclass[11pt]{article}
\usepackage[margin=1in]{geometry}
\usepackage{helvet}
\begin{document}
\section*{CV Content (Rendering Fallback)}
\begin{verbatim}
%s
\end{verbatim}
\end{document}`, result.ModifiedCV) // NO ReplaceAll here!

		_, _ = h.texGenerator.GeneratePDF(safeLatex, pdfFilename, true)
	}

	// Prepare response
	var versionID int
	if versionRecord != nil {
		versionID = versionRecord.ID
	}

	customizeResp := &types.CustomizeCVResponse{
		Status:          "success",
		VersionID:       versionID,
		CustomizedCVURL: cvDownloadURL(versionID),
		MatchScore:      result.MatchScore,
		Modifications:   result.Modifications,
	}

	// Record analytics snapshot if user is authenticated
	if identityID != nil {
		if err := h.repo.RecordAnalyticsSnapshot(identityID, &result.MatchScore, nil, nil); err != nil {
			// Log error but don't fail the request
			fmt.Printf("Failed to record analytics: %v\n", err)
		}
	}

	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(customizeResp); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

func cvDownloadURL(versionID int) string {
	return fmt.Sprintf("/api/latest/download/%d", versionID)
}

// BatchCustomize handles batch CV customization.
func (h *LatestHandler) BatchCustomize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	var batchReq map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&batchReq); err != nil {
		http.Error(w, `{"error": "invalid request"}`, http.StatusBadRequest)

		return
	}

	items, ok := batchReq["items"].([]interface{})
	if !ok || len(items) == 0 {
		http.Error(w, `{"error": "items required"}`, http.StatusBadRequest)

		return
	}

	// Convert items to map format
	itemMaps := make([]map[string]interface{}, len(items))
	for i, item := range items {
		itemMaps[i] = item.(map[string]interface{})
	}

	// Extract user if authenticated
	var identityID *int
	if user := auth.GetUser(r.Context()); user != nil {
		// Map Kratos user to database identity
		if user.KratosID != "" {
			identity, err := h.repo.GetOrCreateIdentity(user.KratosID, user.Email)
			if err != nil {
				// Log error but don't fail the request
				fmt.Printf("Failed to get/create identity: %v\n", err)
			} else {
				identityID = &identity.ID
			}
		}
	}

	// Create batch job with number of items
	jobID, err := h.queue.CreateJob(identityID, len(items))
	if err != nil {
		http.Error(w, `{"error": "failed to create batch job"}`, http.StatusInternalServerError)

		return
	}

	response := map[string]interface{}{
		"job_id": jobID,
		"status": "processing",
	}

	w.WriteHeader(http.StatusAccepted)
	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

// GetVersions retrieves all versions for a CV.
func (h *LatestHandler) GetVersions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	cvIDStr := r.PathValue("cv_id")
	cvID, err := strconv.Atoi(cvIDStr)
	if err != nil {
		http.Error(w, `{"error": "invalid cv_id"}`, http.StatusBadRequest)

		return
	}

	versions, err := h.repo.GetCVVersions(cvID)
	if err != nil {
		http.Error(w, `{"error": "failed to retrieve versions"}`, http.StatusInternalServerError)

		return
	}

	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(versions); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

// GetVersionDetail retrieves a specific version with full details.
func (h *LatestHandler) GetVersionDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	versionIDStr := r.PathValue("version_id")
	versionID, err := strconv.Atoi(versionIDStr)
	if err != nil {
		http.Error(w, `{"error": "invalid version_id"}`, http.StatusBadRequest)

		return
	}

	version, err := h.repo.GetCVVersion(versionID)
	if err != nil {
		http.Error(w, `{"error": "version not found"}`, http.StatusNotFound)

		return
	}

	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(version); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

// CompareVersions compares two CV versions.
func (h *LatestHandler) CompareVersions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	var compareReq map[string]int
	if err := json.NewDecoder(r.Body).Decode(&compareReq); err != nil {
		http.Error(w, `{"error": "invalid request"}`, http.StatusBadRequest)

		return
	}

	version1ID := compareReq["version_id_1"]
	version2ID := compareReq["version_id_2"]

	v1, err := h.repo.GetCVVersion(version1ID)
	if err != nil {
		http.Error(w, `{"error": "version 1 not found"}`, http.StatusNotFound)

		return
	}

	v2, err := h.repo.GetCVVersion(version2ID)
	if err != nil {
		http.Error(w, `{"error": "version 2 not found"}`, http.StatusNotFound)

		return
	}

	comparison := map[string]interface{}{
		"version_1":  v1,
		"version_2":  v2,
		"job_desc_1": v1.JobDescription,
		"job_desc_2": v2.JobDescription,
	}

	// Calculate match score difference if available
	if v2.MatchScore != nil && v1.MatchScore != nil {
		comparison["match_score_diff"] = *v2.MatchScore - *v1.MatchScore
	}

	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(comparison); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

// GetAnalytics retrieves analytics for the current user.
func (h *LatestHandler) GetAnalytics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	var identityID *int

	limit := 50
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil {
			limit = l
		}
	}

	analytics, err := h.collector.GetAnalytics(identityID, limit)
	if err != nil {
		http.Error(w, `{"error": "failed to retrieve analytics"}`, http.StatusInternalServerError)

		return
	}

	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(analytics); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

// GetDashboard retrieves global dashboard statistics.
func (h *LatestHandler) GetDashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	dashboard, err := h.collector.GetDashboard()
	if err != nil {
		http.Error(w, `{"error": "failed to retrieve dashboard"}`, http.StatusInternalServerError)

		return
	}

	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(dashboard); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

// GetBatchStatus retrieves the status of a batch job.
func (h *LatestHandler) GetBatchStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	jobIDStr := r.PathValue("job_id")
	jobID, err := strconv.Atoi(jobIDStr)
	if err != nil {
		http.Error(w, `{"error": "invalid job_id"}`, http.StatusBadRequest)

		return
	}

	jobStatus, err := h.queue.GetBatchJobStatus(jobID)
	if err != nil {
		http.Error(w, `{"error": "job not found"}`, http.StatusNotFound)

		return
	}

	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(jobStatus); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

// DownloadBatch downloads results for a batch job.
func (h *LatestHandler) DownloadBatch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	jobIDStr := r.PathValue("job_id")
	jobID, err := strconv.Atoi(jobIDStr)
	if err != nil {
		http.Error(w, `{"error": "invalid job_id"}`, http.StatusBadRequest)

		return
	}

	// Get batch job and items
	job, err := h.repo.GetBatchJob(jobID)
	if err != nil {
		http.Error(w, `{"error": "job not found"}`, http.StatusInternalServerError)

		return
	}

	items, err := h.repo.GetBatchJobItems(jobID)
	if err != nil {
		http.Error(w, `{"error": "failed to retrieve batch items"}`, http.StatusInternalServerError)

		return
	}

	result := map[string]interface{}{
		"job_id":     job.ID,
		"status":     job.Status,
		"created_at": job.CreatedAt,
		"items":      items,
	}

	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(result); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

// DownloadCV retrieves a customized CV version from the database and serves it as a PDF.
func (h *LatestHandler) DownloadCV(w http.ResponseWriter, r *http.Request) {
	versionIDStr := r.PathValue("version_id")
	versionID, err := strconv.Atoi(versionIDStr)
	if err != nil {
		http.Error(w, `{"error": "invalid version_id"}`, http.StatusBadRequest)

		return
	}

	// Get the CV version from database
	version, err := h.repo.GetCVVersion(versionID)
	if err != nil {
		http.Error(w, `{"error": "version not found"}`, http.StatusNotFound)

		return
	}

	// Generate PDF with retry fallback logic
	pdfFilename := fmt.Sprintf("cv-version-%d", versionID)
	finalLatex := version.CustomizedCV
	isFullLatex := false
	var pdfPath string
	var pdfErr error

	if len(version.CustomizedCV) > 0 {
		importStrings := []string{"\\documentclass", "sammyoina"}
		for _, s := range importStrings {
			if strings.Contains(version.CustomizedCV, s) || strings.Contains(version.CustomizedCV, "\\documentclass") {
				isFullLatex = true

				break
			}
		}
	}

	if isFullLatex {
		// Attempt up to 3 times to fix LaTeX with the compiler agent
		maxRetries := 3
		for i := range maxRetries {
			pdfPath, pdfErr = h.texGenerator.GeneratePDF(finalLatex, pdfFilename, true)
			if pdfErr == nil {
				break // Success!
			}

			// If it's a compilation error, send it to the Compiler Agent
			if strings.Contains(pdfErr.Error(), "COMPILATION_ERROR") {
				fmt.Printf("DownloadCV LaTeX compilation failed (attempt %d). Invoking CompilerAgent...\n", i+1)
				state := &agent.AgentState{
					CurrentVersion:   finalLatex,
					CompilationError: pdfErr.Error(),
					JobDescription:   version.JobDescription,
					// Additional context is not available during download, but the compiler agent mainly needs the error log anyway
					AdditionalContext: []string{},
				}

				newState, agentErr := h.compilerAgent.Execute(r.Context(), state)
				if agentErr == nil && newState.FixedLaTeX != "" {
					finalLatex = newState.FixedLaTeX

					continue
				}
			}

			break
		}
	} else {
		pdfPath, pdfErr = h.texGenerator.GeneratePDF(finalLatex, pdfFilename, false)
	}

	// If we exhausted retries and it STILL failed, fallback to safe PDF
	if pdfErr != nil {
		fmt.Printf("DownloadCV Full LaTeX failed after retries. Falling back to safe PDF: %v\n", pdfErr)

		// Fallback: generate a safe PDF with raw text in a verbatim block
		// We use %% to escape the percent character for fmt.Sprintf
		safeLatex := fmt.Sprintf(`\documentclass[11pt]{article}
\usepackage[margin=1in]{geometry}
\usepackage{helvet}
\begin{document}
\section*{CV Content (Rendering Fallback)}
\begin{verbatim}
%s
\end{verbatim}
\end{document}`, version.CustomizedCV) // NO ReplaceAll here!

		pdfPath, pdfErr = h.texGenerator.GeneratePDF(safeLatex, pdfFilename, true)
	}

	// If PDF generation succeeds, serve the PDF
	if pdfErr == nil {
		pdfContent, err := os.ReadFile(pdfPath)
		if err == nil {
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"cv-version-%d.pdf\"", versionID))
			w.Header().Set("Content-Length", strconv.Itoa(len(pdfContent)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(pdfContent)

			return
		}
	}

	// Fallback: serve the customized CV content as plain text
	// (PDF generation may have failed due to missing LaTeX installation)
	cvContent := []byte(version.CustomizedCV)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"cv-version-%d.txt\"", versionID))
	w.Header().Set("Content-Length", strconv.Itoa(len(cvContent)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(cvContent)
}

// Health checks the health of the service.
func (h *LatestHandler) Health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	health := map[string]interface{}{
		"status":    "ok",
		"version":   "phase-4",
		"database":  "connected",
		"timestamp": time.Now().Format(time.RFC3339),
		"auth":      map[string]interface{}{"enabled": h.authConfig.Enabled},
	}

	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(health); err != nil {
		http.Error(w, `{"error": "failed to encode response"}`, http.StatusInternalServerError)
	}
}

// RenderTemplate renders a raw LaTeX template into a PDF.
func (h *LatestHandler) RenderTemplate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LatexTemplate string `json:"latex_template"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid request"})

		return
	}

	if req.LatexTemplate == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "latex_template is required"})

		return
	}

	// Generate PDF from the raw LaTeX template
	// Use a unique filename to avoid collisions
	filename := fmt.Sprintf("preview-%d", time.Now().UnixNano())
	pdfPath, err := h.texGenerator.GeneratePDF(req.LatexTemplate, filename, true)

	// Clean up temporary files regardless of success
	defer func() {
		extensions := []string{".tex", ".aux", ".log", ".pdf"}
		for _, ext := range extensions {
			_ = os.Remove(filepath.Join(h.outputDir, filename+ext))
		}
	}()

	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("failed to generate PDF: %v", err)})

		return
	}

	// Read the generated PDF
	pdfContent, err := os.ReadFile(pdfPath)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "failed to read generated PDF"})

		return
	}

	// Serve the PDF
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", "attachment; filename=\"preview.pdf\"")
	w.Header().Set("Content-Length", strconv.Itoa(len(pdfContent)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pdfContent)
}
