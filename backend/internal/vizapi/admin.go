package vizapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/joblens/tap/internal/admin"
	"github.com/joblens/tap/internal/auth"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

type AdminDeps struct {
	Service *admin.Service
	Config  *config.Config
	Auth    *auth.Store
	Store   *store.Store
}

// RegisterAdminRoutes 将管理员读写接口与普通用户查询隔离。
func RegisterAdminRoutes(r *gin.RouterGroup, d AdminDeps) {
	authDeps := AuthDeps{Config: d.Config, Auth: d.Auth, Store: d.Store}
	r.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if _, ok := requireAdmin(c, authDeps); !ok {
			return
		}
		if c.Request.Method == http.MethodPost && !requireAdminCSRF(c, authDeps) {
			return
		}
		if d.Service == nil {
			abortDetail(c, 503, "Admin overview is unavailable")
			return
		}
		c.Next()
	})
	r.GET("/overview", func(c *gin.Context) {
		filter, ok := adminJobFilter(c)
		if !ok {
			return
		}
		o, e := d.Service.Overview(c.Request.Context(), c.Query("cluster_name"), filter)
		if e != nil {
			abortDetail(c, 502, e.Error())
			return
		}
		WriteOK(c, o, nil)
	})
	r.GET("/nodes", func(c *gin.Context) {
		filter, ok := adminJobFilter(c)
		if !ok {
			return
		}
		o, e := d.Service.Overview(c.Request.Context(), c.Query("cluster_name"), filter)
		if e != nil {
			abortDetail(c, 502, e.Error())
			return
		}
		from, to := adminPage(c, len(o.Nodes))
		WriteOK(c, gin.H{"items": o.Nodes[from:to], "total": len(o.Nodes)}, nil)
	})
	r.GET("/jobs", func(c *gin.Context) {
		filter, ok := adminJobFilter(c)
		if !ok {
			return
		}
		o, e := d.Service.Overview(c.Request.Context(), c.Query("cluster_name"), filter)
		if e != nil {
			abortDetail(c, 502, e.Error())
			return
		}
		from, to := adminPage(c, len(o.Jobs))
		WriteOK(c, gin.H{"items": o.Jobs[from:to], "total": len(o.Jobs)}, nil)
	})
	r.GET("/nodes/:id", func(c *gin.Context) {
		filter, ok := adminJobFilter(c)
		if !ok {
			return
		}
		n, list, e := d.Service.Node(c.Request.Context(), c.Param("id"), filter)
		if e != nil {
			abortDetail(c, 404, e.Error())
			return
		}
		WriteOK(c, struct {
			admin.Node
			Jobs []admin.Job `json:"jobs"`
		}{n, list}, nil)
	})
	bind := func(c *gin.Context) (admin.BatchRequest, bool) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
		var req admin.BatchRequest
		if e := c.ShouldBindJSON(&req); e != nil {
			abortDetail(c, 422, "Invalid batch request")
			return req, false
		}
		return req, true
	}
	r.POST("/collection-batches/preview", func(c *gin.Context) {
		req, ok := bind(c)
		if !ok {
			return
		}
		v, e := d.Service.Preview(c.Request.Context(), req)
		if e != nil {
			abortDetail(c, 422, e.Error())
			return
		}
		WriteOK(c, v, nil)
	})
	r.POST("/collection-batches", func(c *gin.Context) {
		req, ok := bind(c)
		if !ok {
			return
		}
		user, _ := currentUser(c, authDeps)
		b, e := d.Service.CreateBatch(c.Request.Context(), user.Username, req)
		if e != nil {
			status := 422
			if errors.Is(e, store.ErrAdminBatchConflict) {
				status = 409
			}
			abortDetail(c, status, e.Error())
			return
		}
		c.JSON(http.StatusAccepted, OK(b, nil))
	})
	r.GET("/collection-batches", func(c *gin.Context) {
		list, e := d.Service.ListBatches(c.Request.Context())
		if e != nil {
			abortDetail(c, 500, e.Error())
			return
		}
		WriteOK(c, gin.H{"items": list}, nil)
	})
	r.GET("/collection-batches/:id", func(c *gin.Context) {
		b, e := d.Service.GetBatch(c.Request.Context(), c.Param("id"))
		if e != nil {
			abortDetail(c, 404, e.Error())
			return
		}
		WriteOK(c, b, nil)
	})
}

func adminJobFilter(c *gin.Context) (jobs.AdminJobFilter, bool) {
	query := c.Request.URL.Query()
	for _, key := range []string{"hepjob_job_type", "hepjob_real_group"} {
		if len(query[key]) > 1 {
			abortDetail(c, 422, "Each ClassAd filter accepts a single value")
			return jobs.AdminJobFilter{}, false
		}
	}
	filter := jobs.AdminJobFilter{JobType: query.Get("hepjob_job_type"), RealGroup: query.Get("hepjob_real_group")}
	if err := filter.Validate(); err != nil {
		abortDetail(c, 422, err.Error())
		return jobs.AdminJobFilter{}, false
	}
	filter.JobType = strings.TrimSpace(filter.JobType)
	filter.RealGroup = strings.TrimSpace(filter.RealGroup)
	return filter, true
}

func adminPage(c *gin.Context, total int) (int, int) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "100"))
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 500 {
		limit = 100
	}
	if page > total/limit+1 {
		return total, total
	}
	from := (page - 1) * limit
	if from > total {
		from = total
	}
	to := from + limit
	if to > total {
		to = total
	}
	return from, to
}
