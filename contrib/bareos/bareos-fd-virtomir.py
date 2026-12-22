"""Entry point of the VirtoMir plugin for the Bareos file daemon (see README.md)."""

import bareosfd
import BareosFdWrapper
from BareosFdPluginVirtoMir import BareosFdPluginVirtoMir
from BareosFdWrapper import *  # noqa: F401,F403 - the callbacks Bareos looks for


def load_bareos_plugin(plugindef):
    BareosFdWrapper.bareos_fd_plugin_object = BareosFdPluginVirtoMir(plugindef)
    return bareosfd.bRC_OK
