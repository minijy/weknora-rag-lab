package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// RefreshSourceCatalog snapshots one already-authorized tenant/KB and persists
// only its catalog-owned metadata. Serializable transactions prevent publishing
// a partially updated epoch; concurrent-update failures are returned, not hidden.
func (r *knowledgeRepository) RefreshSourceCatalog(ctx context.Context, tenant uint64, kb string) ([]*types.Knowledge, error) {
	if tenant == 0 || kb == "" {
		return nil, fmt.Errorf("source catalog requires tenant and knowledge base")
	}
	var rows []*types.Knowledge
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("tenant_id = ? AND knowledge_base_id = ?", tenant, kb).Order("id").Find(&rows).Error; err != nil {
			return err
		}
		catalog := reranking.BuildSourceCatalog(rows)
		for _, k := range rows {
			before := string(k.Metadata)
			if err := reranking.SetSourceDescriptor(k, catalog[k.ID]); err != nil {
				return err
			}
			if before == string(k.Metadata) {
				continue
			}
			if err := tx.Model(&types.Knowledge{}).Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?", tenant, kb, k.ID).UpdateColumn("metadata", k.Metadata).Error; err != nil {
				return err
			}
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	return rows, nil
}
