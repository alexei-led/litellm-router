from pickup import arrange

LANES = {"split": "pickup", "priority": "express", "standard": "ground"}

def send(lane, zone):
    if lane == "pickup":
        return arrange(zone)
    return lane + "-" + zone
