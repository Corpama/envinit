package checker

import (
	"fmt"
	"sort"
	"strings"

	"envinit/internal/spec"
)

// counterClass is the three-state verdict for a counter delta.
type counterClass string

const (
	counterClassPass   counterClass = "pass"
	counterClassWarn   counterClass = "warn"
	counterClassIgnore counterClass = "ignore"
)

type counterPrefixRule struct {
	prefix string
	class  counterClass
}

type counterWhitelist struct {
	exact    map[string]counterClass
	prefixes []counterPrefixRule
	// Counts are reported so an operator can confirm the configuration took
	// effect.
	builtinPass   int
	builtinWarn   int
	configPass    int
	configWarn    int
	configIgnore  int
	configApplied bool
}

func newCounterWhitelist(cfg spec.CheckCounterWhitelist) *counterWhitelist {
	w := &counterWhitelist{exact: map[string]counterClass{}}
	for _, entry := range builtinPassCounters {
		w.add(entry, counterClassPass)
	}
	w.builtinPass = len(w.exact)
	for _, entry := range builtinWarnCounters {
		w.add(entry, counterClassWarn)
	}
	w.builtinWarn = len(w.exact) - w.builtinPass
	w.applyConfig(cfg)
	return w
}

func (w *counterWhitelist) add(entry string, class counterClass) {
	key := spec.NormalizeCounterName(entry)
	if key == "" {
		return
	}
	if strings.HasSuffix(key, "*") {
		w.prefixes = append(w.prefixes, counterPrefixRule{prefix: strings.TrimSuffix(key, "*"), class: class})
		return
	}
	w.exact[key] = class
}

// applyConfig lets the bundle reclassify or blacklist builtin names. A name
// present in more than one group is rejected by bundle validation, so the last
// assignment here is deterministic.
func (w *counterWhitelist) applyConfig(cfg spec.CheckCounterWhitelist) {
	if cfg.Empty() {
		return
	}
	w.configApplied = true
	w.configPass = len(cfg.Pass)
	w.configWarn = len(cfg.Warn)
	w.configIgnore = len(cfg.Ignore)
	for _, entry := range cfg.Ignore {
		w.add(entry, counterClassIgnore)
	}
	for _, entry := range cfg.Pass {
		w.add(entry, counterClassPass)
	}
	for _, entry := range cfg.Warn {
		w.add(entry, counterClassWarn)
	}
}

func (w *counterWhitelist) classify(name string) counterClass {
	key := spec.NormalizeCounterName(name)
	if key == "" {
		return counterClassIgnore
	}
	if class, ok := w.exact[key]; ok {
		return class
	}
	for _, rule := range w.prefixes {
		if rule.prefix != "" && strings.HasPrefix(key, rule.prefix) {
			return rule.class
		}
	}
	return counterClassIgnore
}

func (w *counterWhitelist) summary() string {
	if !w.configApplied {
		return fmt.Sprintf("counter whitelist: %d builtin entries (pass=%d, warn=%d); no bundle override", w.builtinPass+w.builtinWarn, w.builtinPass, w.builtinWarn)
	}
	return fmt.Sprintf("counter whitelist: %d builtin entries (pass=%d, warn=%d); from bundle pass=%d warn=%d ignore=%d",
		w.builtinPass+w.builtinWarn, w.builtinPass, w.builtinWarn, w.configPass, w.configWarn, w.configIgnore)
}

// builtinPassCounters grow on a healthy link running at full line rate:
// congestion control, flow control and corrected FEC.
var builtinPassCounters = []string{
	// Mellanox (mlx5)
	"port_xmit_wait",
	"np_cnp_sent",
	"np_ecn_marked_roce_packets",
	"rp_cnp_handled",
	"rp_cnp_ignored",
	"roce_slow_restart",
	"roce_slow_restart_cnps",
	"roce_slow_restart_trans",
	"rx_pause_ctrl_phy",
	"tx_pause_ctrl_phy",
	"rx_prio#_pause",
	"rx_prio#_pause_duration",
	"rx_prio#_pause_transition",
	"tx_prio#_pause",
	"tx_prio#_pause_duration",
	"rx_prio#_marked",
	"rx_corrected_bits_phy",
	// Huawei (hns3 / hns_roce)
	"mac_rx_mac_pause_num",
	"mac_tx_mac_pause_num",
	"mac_rx_pause_xoff_time",
	"mac_tx_pause_xoff_time",
	"mac_rx_pfc_pkt_num",
	"mac_tx_pfc_pkt_num",
	"mac_rx_pfc_pri#_pkt_num",
	"mac_tx_pfc_pri#_pkt_num",
	"mac_rx_pfc_pri#_xoff_time",
	"mac_tx_pfc_pri#_xoff_time",
	"rx_cnp_pkt",
	"tx_cnp_pkt",
	"ecn_doorbell",
	// Broadcom (bnxt_en / bnxt_re)
	"rx_pause_frames",
	"tx_pause_frames",
	"rx_pfc_frames",
	"tx_pfc_frames",
	"rx_pfc_ena_frames_pri#",
	"tx_pfc_ena_frames_pri#",
	"pfc_pri#_rx_duration_us",
	"pfc_pri#_tx_duration_us",
	"pfc_pri#_rx_transitions",
	"pfc_pri#_tx_transitions",
	"continuous_pause_events",
	"resume_pause_events",
	"continuous_roce_pause_events",
	"resume_roce_pause_events",
	"rx_corrected_bits",
	"rx_fec_corrected_blocks",
	"np_cnp_pkts",
	// Intel (ice / i40e / irdma)
	"link_xon_rx.nic",
	"link_xon_tx.nic",
	"link_xoff_rx.nic",
	"link_xoff_tx.nic",
	"rx_priority#_xon.nic",
	"rx_priority#_xoff.nic",
	"tx_priority#_xon.nic",
	"tx_priority#_xoff.nic",
	"port.link_xon_rx",
	"port.link_xon_tx",
	"port.link_xoff_rx",
	"port.link_xoff_tx",
	"port.rx_priority#_xon_rx",
	"port.rx_priority#_xoff_rx",
	"port.tx_priority#_xon_tx",
	"port.tx_priority#_xoff_tx",
	"port.rx_priority#_xon_2_xoff",
	"cnpHandled",
	"cnpIgnored",
	"cnpSent",
	"RxECNMrkd",
	"ord limit count",
	"ird limit count",
	// ethtool --include-statistics --show-fec
	"corrected_blocks",
	"corrected_bits",
}

// builtinWarnCounters indicate a real problem. They never fail the check; they
// are reported in yellow and collected in the warning summary.
var builtinWarnCounters = []string{
	// Mellanox (mlx5): physical layer and frame errors
	"rx_crc_errors_phy",
	"rx_symbol_err_phy",
	"rx_pcs_symbol_err_phy",
	"phy_raw_errors_lane#",
	"rx_err_lane#_phy",
	"rx_in_range_len_errors_phy",
	"rx_out_of_range_len_phy",
	"rx_oversize_pkts_phy",
	"rx_undersize_pkts_phy",
	"rx_fragments_phy",
	"rx_jabbers_phy",
	"rx_unsupported_op_phy",
	"link_down_events_phy",
	// Mellanox: drops and buffers
	"rx_discards_phy",
	"tx_discards_phy",
	"tx_errors_phy",
	"rx_out_of_buffer",
	"rx_buff_alloc_err",
	"rx#_buff_alloc_err",
	"rx_buffer_passed_thres_phy",
	"rx_prio#_buf_discard",
	"rx_prio#_discards",
	"rx_prio#_cong_discard",
	"rx_steer_missed_packets",
	"rx_oversize_pkts_buffer",
	"dev_internal_queue_oob",
	// Mellanox: module and board level
	"module_unplug",
	"module_bus_stuck",
	"module_high_temp",
	"module_bad_shorted",
	"outbound_pci_stalled_rd",
	"outbound_pci_stalled_wr",
	"tx_pause_storm_warning_events",
	"tx_pause_storm_error_events",
	// Mellanox: RDMA port counters
	"symbol_error",
	"link_error_recovery",
	"link_downed",
	"port_rcv_errors",
	"port_rcv_remote_physical_errors",
	"port_rcv_switch_relay_errors",
	"port_rcv_constraint_errors",
	"port_xmit_constraint_errors",
	"port_xmit_discards",
	"local_link_integrity_errors",
	"excessive_buffer_overrun_errors",
	"VL15_dropped",
	// Mellanox: RDMA hardware counters
	"duplicate_request",
	"implied_nak_seq_err",
	"local_ack_timeout_err",
	"out_of_buffer",
	"out_of_sequence",
	"packet_seq_err",
	"rnr_nak_retry_err",
	"rx_icrc_encapsulated",
	"req_cqe_error",
	"req_cqe_flush_error",
	"req_remote_access_errors",
	"req_remote_invalid_request",
	"resp_cqe_error",
	"resp_cqe_flush_error",
	"resp_local_length_error",
	"resp_remote_access_errors",
	"roce_adp_retrans",
	"roce_adp_retrans_to",
	// Huawei (hns3 / hns_roce)
	"mac_rx_fcs_err_pkt_num",
	"mac_rx_bad_pkt_num",
	"mac_tx_bad_pkt_num",
	"mac_rx_undersize_pkt_num",
	"mac_rx_oversize_pkt_num",
	"mac_rx_fragment_pkt_num",
	"mac_rx_undermin_pkt_num",
	"mac_rx_jabber_pkt_num",
	"mac_tx_err_all_pkt_num",
	"mac_rx_1519_max_bad_pkt_num",
	"mac_tx_1519_max_bad_pkt_num",
	"rx#_errors",
	"rx#_err_pkt_len",
	"rx#_err_bd_num",
	"rx#_l2_err",
	"rx#_l3l4_csum_err",
	"rx#_dropped",
	"tx#_dropped",
	"tx#_vlan_err",
	"tx#_l4_proto_err",
	"tx#_l2l3l4_err",
	"tx#_tso_err",
	"tx#_skb2sgl_err",
	"tx#_map_sg_err",
	"tx#_copy_bits_err",
	"rx_err_pkt",
	"tx_err_pkt",
	"trp_get_mpt_err_pkt",
	"trp_get_irrl_err_pkt",
	// Broadcom (bnxt_en / bnxt_re)
	"rx_fcs_err_frames",
	"rx_align_err_frames",
	"rx_ovrsz_frames",
	"rx_jbr_frames",
	"rx_mtu_err_frames",
	"rx_undrsz_frames",
	"rx_runt_frames",
	"rx_stat_discard",
	"rx_stat_err",
	"rx_discard_packets_cos#",
	"rx_discard_bytes_cos#",
	"rx_buffer_passed_threshold",
	"rx_pcs_symbol_err",
	"rx_fec_uncorrectable_blocks",
	"rx_filter_miss",
	"link_down_events",
	"tx_fcs_err_frames",
	"tx_err",
	"tx_fifo_underruns",
	"tx_stat_discard",
	"tx_stat_error",
	"tx_jabber_frames",
	"tx_xthol_frames",
	"lpbk_rx_discards",
	"rx#_discards",
	"rx#_drops",
	"rx#_l4_csum_errors",
	"rx_total_l4_csum_errors",
	"recoverable_errors",
	"tx_roce_errors",
	"tx_roce_discards",
	"rx_roce_errors",
	"rx_roce_discards",
	"max_retry_exceeded",
	"unrecoverable_err",
	"bad_resp_err",
	"local_qp_op_err",
	"local_protection_err",
	"mem_mgmt_op_err",
	"remote_op_err",
	"res_*",
	"to_retransmits",
	"seq_err_naks_rcvd",
	"rnr_naks_rcvd",
	"missing_resp",
	"oos_drop_count",
	// Intel (ice / i40e / irdma)
	"rx_dropped.nic",
	"rx_crc_errors.nic",
	"illegal_bytes.nic",
	"rx_undersize.nic",
	"rx_fragments.nic",
	"rx_oversize.nic",
	"rx_jabber.nic",
	"rx_csum_bad.nic",
	"rx_eipe_error.nic",
	"mac_local_faults.nic",
	"mac_remote_faults.nic",
	"tx_dropped_link_down.nic",
	"tx_errors.nic",
	"tx_timeout.nic",
	"rx_dropped",
	"rx_alloc_fail",
	"rx_pg_alloc_fail",
	"port.rx_discards",
	"port.rx_crc_errors",
	"port.illegal_bytes",
	"port.rx_length_errors",
	"port.rx_undersize",
	"port.rx_fragments",
	"port.rx_oversize",
	"port.rx_jabber",
	"port.rx_csum_bad",
	"port.mac_local_faults",
	"port.mac_remote_faults",
	"port.tx_dropped_link_down",
	"port.tx_errors",
	"port.tx_timeout",
	"ip4InDiscards",
	"ip6InDiscards",
	"ip4InTruncatedPkts",
	"ip6InTruncatedPkts",
	"ip4OutNoRoutes",
	"ip6OutNoRoutes",
	"rxVlanErrors",
	"RetransSegs",
	"tcpRetransSegs",
	"InOptErrors",
	"tcpInOptErrors",
	"InProtoErrors",
	"tcpInProtoErrors",
	"RNR sent",
	"RNR received",
	"Nak Sequence Error",
	"Nak Sequence Error Implied",
	"RTO",
	"Rcvd Out of order packets",
	"CRC errors",
	// ethtool --include-statistics --show-fec
	"uncorrectable_blocks",
}

// sortedUnrecognized returns the ignored counter names in a stable order.
func sortedUnrecognized(names map[string]bool) []string {
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
