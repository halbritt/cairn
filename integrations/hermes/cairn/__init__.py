"""Cairn MemoryProvider plugin for Hermes Agent (hermes_sdk)."""
from hermes_sdk import Plugin

from .provider import CairnProvider

plugin = Plugin()
plugin.memory(CairnProvider)
