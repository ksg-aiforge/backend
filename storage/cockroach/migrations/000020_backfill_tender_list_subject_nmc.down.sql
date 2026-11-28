UPDATE procurement_list_unit SET list_software_verdict = NULL, list_nmc_state = NULL
WHERE list_software_verdict IS NOT NULL OR list_nmc_state IS NOT NULL;
