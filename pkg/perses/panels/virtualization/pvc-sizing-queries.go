package virtualization

const (
	PVCOriginalMetric = "kubevirt_cdi_pvc_original_requested_size_bytes"
	pvcNameKey        = "cluster, namespace, persistentvolumeclaim"
	pvcKey            = pvcNameKey + ", uid, storageclass"
	pvcScope          = `{cluster=~"$cluster", namespace=~"$namespace", persistentvolumeclaim=~"$persistentvolumeclaim", storageclass=~"$storageclass"} @ end()`
	pvcByIdentity     = "max by (" + pvcKey + ") ("
	pvcOriginal       = pvcByIdentity + PVCOriginalMetric + pvcScope + ")"
	pvcOverhead       = pvcByIdentity + "kubevirt_cdi_pvc_filesystem_overhead_bytes" + pvcScope + ")"
	pvcAllocated      = pvcByIdentity + "kubevirt_cdi_pvc_allocated_size_bytes" + pvcScope + ")"
	pvcSpecByName     = `max by (` + pvcNameKey + `) (kube_persistentvolumeclaim_resource_requests_storage_bytes{cluster=~"$cluster", namespace=~"$namespace", persistentvolumeclaim=~"$persistentvolumeclaim"} @ end())`
	pvcSpec           = "(0 * " + pvcOriginal + " + on (" + pvcNameKey + ") group_left " + pvcSpecByName + ")"

	// Restrict all totals to the same measured population. A missing overhead
	// label is not zero: CDI did not use its overhead/minimum sizing pipeline.
	pvcMeasured = "(" + pvcOriginal + " and " + pvcAllocated + " and " + pvcOverhead + " and on (" + pvcNameKey + ") " + pvcSpecByName + ")"
	pvcExtra    = "(" + pvcAllocated + " - " + pvcMeasured + ")"
	pvcInflated = "(" + pvcExtra + " > 0)"
	pvcRows     = " and " + pvcInflated

	pvcSumRequested = "sum(" + pvcMeasured + ")"
	pvcSumAllocated = "sum(" + pvcAllocated + " and " + pvcMeasured + ")"
	pvcSumExtra     = "sum(" + pvcExtra + ")"
	pvcSumPercent   = "100 * " + pvcSumExtra + " / (" + pvcSumRequested + " > 0)"
	pvcMinOrResize  = "clamp_min(" + pvcSpec + " - " + pvcOriginal + " - " + pvcOverhead + ", 0)"
	pvcVendor       = "clamp_min(" + pvcAllocated + " - " + pvcSpec + ", 0)"
	pvcPercent      = "100 * " + pvcExtra + " / (" + pvcOriginal + " > 0)"

	// Profile metadata is optional. Keep the class subtotal even if the
	// profile is absent or its provisioner cannot be uniquely identified.
	profileLabels     = "provisioner, minsupportedsizecomparison"
	pvcProfiles       = `group by (cluster, storageclass, ` + profileLabels + `) (kubevirt_cdi_storageprofile_info{cluster=~"$cluster",storageclass=~"$storageclass"} @ end() == 1)`
	pvcUniqueProfiles = "(" + pvcProfiles + " and on(cluster, storageclass) (count by(cluster, storageclass)(" + pvcProfiles + ") == 1))"
	pvcClassExtra     = "sum by(cluster, storageclass)(" + pvcExtra + ")"
	pvcClassSummary   = "(" + pvcClassExtra + " * on(cluster, storageclass) group_left(" + profileLabels + ") " + pvcUniqueProfiles + ") or on(cluster, storageclass) " + pvcClassExtra
	pvcVMRefs         = `group by (` + pvcNameKey + `, name) (kubevirt_vm_disk_allocated_size_bytes{cluster=~"$cluster",namespace=~"$namespace",persistentvolumeclaim=~"$persistentvolumeclaim",persistentvolumeclaim!=""} @ end())`
	pvcVMs            = pvcVMRefs + ` and on (` + pvcNameKey + `) ` + pvcInflated
	pvcUniqueVM       = "(" + pvcVMRefs + " and on(" + pvcNameKey + ") (count by(" + pvcNameKey + ")(" + pvcVMRefs + ") == 1))"
	pvcWithProfile    = "((" + pvcInflated + " * on(cluster, storageclass) group_left(" + profileLabels + ") " + pvcUniqueProfiles + ") or on(" + pvcKey + ") " + pvcInflated + ")"
	pvcDetails        = "(" + pvcWithProfile + " * on(" + pvcNameKey + ") group_left(name) " + pvcUniqueVM + ") or on(" + pvcKey + ") " + pvcWithProfile
)
