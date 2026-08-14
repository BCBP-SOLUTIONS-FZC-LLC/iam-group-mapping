package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	gincommon "github.com/bcbp/platform-gincommon"
)

// respondDomainError translates a domain.Error's code into the correct
// HTTP status and writes the standard error envelope. Errors with no
// recognized domain code (i.e. an unexpected infrastructure failure) are
// treated as internal_server_error, never leaking implementation detail.
func respondDomainError(c *gin.Context, err error) {
	code, ok := domain.CodeOf(err)
	if !ok {
		gincommon.RespondError(c, http.StatusInternalServerError, domain.ErrCodeInternal)
		return
	}

	status := http.StatusInternalServerError
	switch code {
	case domain.ErrCodeInvalidRole, domain.ErrCodeInvalidRequest:
		status = http.StatusBadRequest
	case domain.ErrCodeDepartmentNotInCatalog:
		status = http.StatusUnprocessableEntity
	case domain.ErrCodeCatalogUnavailable:
		status = http.StatusServiceUnavailable
	}
	gincommon.RespondError(c, status, code)
}

func respondInvalidRequest(c *gin.Context) {
	gincommon.RespondError(c, http.StatusBadRequest, domain.ErrCodeInvalidRequest)
}
