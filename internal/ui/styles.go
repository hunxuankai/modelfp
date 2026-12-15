package ui

import "charm.land/lipgloss/v2"

var (
	styleHeader = lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	styleOK     = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	styleWarn   = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	styleErr    = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	styleDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	styleDetail = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).PaddingLeft(4)
	styleAccent = lipgloss.NewStyle().Bold(true)
)
